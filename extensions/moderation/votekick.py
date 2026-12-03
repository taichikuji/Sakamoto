import logging
from asyncio import Task, create_task, sleep
from os import makedirs, path
from time import time
from typing import TYPE_CHECKING

from aiosqlite import connect
from discord import (
    ButtonStyle,
    Colour,
    Embed,
    HTTPException,
    Interaction,
    Member,
    Message,
    NotFound,
    StageChannel,
    VoiceChannel,
    app_commands,
)
from discord.ext import commands
from discord.ui import Button, View, button

from extensions.core.analytics import mark_app_command_failed

if TYPE_CHECKING:
    from main import Sakamoto

logger = logging.getLogger(__name__)


class VotekickView(View):
    """Interactive vote controls for a Voice Votekick."""

    def __init__(
        self,
        bot: Sakamoto,
        required_votes: int,
        target: Member,
        channel: VoiceChannel | StageChannel,
    ):
        super().__init__(timeout=60.0)
        self.bot = bot
        self.required_votes = required_votes
        self.target = target
        self.channel = channel
        self.yes_votes: set[int] = set()
        self.no_votes: set[int] = set()
        self.message: Message | None = None

    async def interaction_check(self, interaction: Interaction) -> bool:
        """Authorize a vote against the original voice channel."""
        if self.is_finished():
            await interaction.response.send_message(
                "This votekick has ended.", ephemeral=True
            )
            return False

        user = interaction.user
        if (
            not isinstance(user, Member)
            or not user.voice
            or user.voice.channel != self.channel
        ):
            await interaction.response.send_message(
                ":x: You must be in the original voice channel to vote.",
                ephemeral=True,
            )
            return False

        if user.id == self.target.id:
            await interaction.response.send_message(
                ":x: The votekick target cannot vote.", ephemeral=True
            )
            return False

        if not self.target.voice or self.target.voice.channel != self.channel:
            await interaction.response.send_message(
                ":x: The votekick target is no longer in the voice channel.",
                ephemeral=True,
            )
            return False

        if user.id in self.yes_votes or user.id in self.no_votes:
            await interaction.response.send_message(
                ":x: You have already voted.", ephemeral=True
            )
            return False

        return True

    def disable_all_buttons(self):
        """Disable every vote control."""
        for item in self.children:
            if isinstance(item, Button):
                item.disabled = True

    async def finish_embed(self, status: str, description: str, color: Colour) -> None:
        """Show the final outcome without leaving active controls or an expiry hint."""
        self.disable_all_buttons()
        if self.message is None:
            return

        embed = self.message.embeds[0]
        embed.title = status
        embed.description = description
        embed.color = color
        embed.remove_footer()
        try:
            await self.message.edit(embed=embed, view=self)
        except HTTPException:
            logger.warning(
                "Could not update the finished votekick card.", exc_info=True
            )

    async def on_timeout(self) -> None:
        """Mark an unresolved Voice Votekick as expired."""
        await self.finish_embed(
            "Votekick expired",
            f"The vote to remove {self.target.mention} closed without enough votes.",
            Colour.light_grey(),
        )

    async def update_embed(self, interaction: Interaction):
        """Update the displayed vote counts."""
        if self.message:
            embed = self.message.embeds[0]
            embed.set_field_at(
                1,
                name="Votes",
                value=(f"Yes: {len(self.yes_votes)} · No: {len(self.no_votes)}"),
                inline=True,
            )
            await interaction.response.edit_message(embed=embed, view=self)

    @button(label="Yes", style=ButtonStyle.green)
    async def yes_button(self, interaction: Interaction, _button: Button):
        """Record an affirmative vote and complete a successful Votekick."""
        self.yes_votes.add(interaction.user.id)
        if len(self.yes_votes) < self.required_votes:
            await self.update_embed(interaction)
            return

        self.stop()
        self.disable_all_buttons()
        try:
            await self.update_embed(interaction)
        except HTTPException:
            logger.warning("Could not update the deciding vote", exc_info=True)

        kicked = False
        if self.target.voice and self.target.voice.channel == self.channel:
            try:
                await self.target.move_to(None, reason="Votekick successful.")
            except Exception:
                logger.exception("Failed to move %s during votekick.", self.target)
            else:
                kicked = True

        try:
            if kicked and isinstance(
                cog := self.bot.get_cog("ModerationCog"), ModerationCog
            ):
                await cog.ban_temporarily(self.target, self.channel)
        finally:
            await self.finish_embed(
                "Votekick passed" if kicked else "Votekick ended",
                f"{self.target.mention} was removed from the voice channel."
                if kicked
                else f"{self.target.mention} was not removed from the voice channel.",
                Colour.green() if kicked else Colour.red(),
            )

    @button(label="No", style=ButtonStyle.red)
    async def no_button(self, interaction: Interaction, _button: Button):
        """Record a negative vote."""
        self.no_votes.add(interaction.user.id)
        await self.update_embed(interaction)


class ModerationCog(commands.Cog):
    """Cog for moderation commands."""

    def __init__(self, bot: Sakamoto):
        self.bot = bot
        self.votekicks: dict[int, Message] = {}
        self._unban_tasks: set[Task] = set()

    async def cog_load(self):
        makedirs(path.dirname(self.bot.db_path), exist_ok=True)
        async with connect(self.bot.db_path, isolation_level=None) as db:
            await db.execute("""
                CREATE TABLE IF NOT EXISTS votekick_bans (
                    channel_id INTEGER NOT NULL,
                    member_id INTEGER NOT NULL,
                    expires_at REAL NOT NULL,
                    previous_connect INTEGER,
                    PRIMARY KEY (channel_id, member_id)
                )
            """)
            async with db.execute("SELECT * FROM votekick_bans") as cursor:
                pending_bans = await cursor.fetchall()

        for row in pending_bans:
            self._schedule_unban(*row)

    def cog_unload(self):
        for task in self._unban_tasks:
            task.cancel()
        self._unban_tasks.clear()

    async def ban_temporarily(self, member: Member, channel):
        expires_at = time() + 60
        overwrite = channel.overwrites_for(member)
        previous_connect = overwrite.connect
        async with connect(self.bot.db_path, isolation_level=None) as db:
            await db.execute(
                "INSERT OR REPLACE INTO votekick_bans VALUES (?, ?, ?, ?)",
                (channel.id, member.id, expires_at, previous_connect),
            )
        overwrite.connect = False
        await channel.set_permissions(member, overwrite=overwrite)
        self._schedule_unban(channel.id, member.id, expires_at, previous_connect)

    def _schedule_unban(self, channel_id, member_id, expires_at, previous_connect):
        task = create_task(
            self.unban_after_delay(channel_id, member_id, expires_at, previous_connect)
        )
        self._unban_tasks.add(task)
        task.add_done_callback(self._unban_tasks.discard)

    async def unban_after_delay(
        self, channel_id, member_id, expires_at, previous_connect
    ):
        """Remove a persisted Temporary Rejoin Ban after its deadline."""
        try:
            await sleep(max(0, expires_at - time()))
            await self.bot.wait_until_ready()
            try:
                channel = await self.bot.fetch_channel(channel_id)
                member = channel.guild.get_member(member_id)
                if member is None:
                    member = await self.bot.fetch_user(member_id)
                overwrite = channel.overwrites_for(member)
                if overwrite.connect is False:
                    overwrite.connect = (
                        None if previous_connect is None else bool(previous_connect)
                    )
                    await channel.set_permissions(
                        member,
                        overwrite=None if overwrite.is_empty() else overwrite,
                    )
            except NotFound:
                pass

            async with connect(self.bot.db_path, isolation_level=None) as db:
                await db.execute(
                    "DELETE FROM votekick_bans WHERE channel_id = ? AND member_id = ?",
                    (channel_id, member_id),
                )
        except Exception as error:
            logger.warning("Could not expire ban in %s: %s", channel_id, error)

    @app_commands.command(
        name="votekick",
        description="Start a vote to kick a user from the current voice channel.",
    )
    @app_commands.describe(
        member="Member to vote to remove from the current voice channel."
    )
    # Guard clauses keep each rejected Voice Votekick case self-contained.
    async def votekick(self, interaction: Interaction, member: Member):
        """Start a Voice Votekick for a member in the caller's channel."""
        if not interaction.guild:
            await interaction.response.send_message(
                ":x: This command can only be used in a server.", ephemeral=True
            )
            mark_app_command_failed(interaction)
            return

        if not isinstance(author := interaction.user, Member):
            await interaction.response.send_message(
                ":x: You must be a member of this server to use this command.",
                ephemeral=True,
            )
            mark_app_command_failed(interaction)
            return

        if not (author_voice := author.voice) or not (
            voice_channel := author_voice.channel
        ):
            await interaction.response.send_message(
                ":x: You must be in a voice channel to start a votekick.",
                ephemeral=True,
            )
            mark_app_command_failed(interaction)
            return

        if not (member_voice := member.voice) or member_voice.channel != voice_channel:
            await interaction.response.send_message(
                f":x: {member.mention} is not in your voice channel.", ephemeral=True
            )
            mark_app_command_failed(interaction)
            return

        if member.id == author.id:
            await interaction.response.send_message(
                ":x: You cannot votekick yourself.", ephemeral=True
            )
            mark_app_command_failed(interaction)
            return

        if member.bot:
            await interaction.response.send_message(
                ":x: You cannot votekick a bot.", ephemeral=True
            )
            mark_app_command_failed(interaction)
            return

        if member.id in self.votekicks:
            await interaction.response.send_message(
                f":x: A votekick for {member.mention} is already in progress.",
                ephemeral=True,
            )
            mark_app_command_failed(interaction)
            return

        member_count = sum(
            1
            for channel_member in voice_channel.members
            if not channel_member.bot and channel_member.id != member.id
        )
        required_votes = (member_count * 2 + 2) // 3

        embed = Embed(
            title=f"Votekick for {member.display_name}",
            description=f"Started by {author.mention}.",
            color=self.bot.color,
        )
        embed.add_field(name="Yes votes required", value=str(required_votes))
        embed.add_field(name="Votes", value="Yes: 0 · No: 0")
        view = VotekickView(self.bot, required_votes, member, voice_channel)
        embed.set_footer(text=f"Closes after {view.timeout:g} seconds of inactivity.")

        await interaction.response.send_message(embed=embed, view=view)
        message = await interaction.original_response()
        view.message = message
        self.votekicks[member.id] = message

        await view.wait()
        self.votekicks.pop(member.id, None)


async def setup(bot: Sakamoto):
    """Add the ModerationCog to the bot."""
    await bot.add_cog(ModerationCog(bot))
