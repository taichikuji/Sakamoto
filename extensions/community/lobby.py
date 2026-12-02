import logging
from os import makedirs, path
from typing import TYPE_CHECKING

from aiosqlite import connect
from discord import (
    ButtonStyle,
    Embed,
    HTTPException,
    Interaction,
    Member,
    NotFound,
    Object,
    PermissionOverwrite,
    Role,
    StageChannel,
    VoiceChannel,
    VoiceState,
    app_commands,
)
from discord.ext import commands
from discord.ui import Button, Modal, TextInput, View, button

from extensions.core.analytics import mark_app_command_failed

if TYPE_CHECKING:
    from main import Sakamoto

logger = logging.getLogger(__name__)


class VoiceControlView(View):
    def __init__(self, channel: VoiceChannel, owner: Member):
        super().__init__(timeout=None)
        self.channel = channel
        self.owner = owner
        self.connect_overwrites: dict[Role | Member, bool | None] = {}

    async def interaction_check(self, interaction: Interaction) -> bool:
        if interaction.user != self.owner:
            await interaction.response.send_message(
                ":x: You don't own this channel!", ephemeral=True
            )
            return False
        return True

    @button(label="Lock", style=ButtonStyle.red)
    async def lock_channel(self, interaction: Interaction, button: Button) -> None:
        if interaction.guild is None:
            return

        overwrites = self.channel.overwrites
        default_role = interaction.guild.default_role
        overwrites.setdefault(default_role, self.channel.overwrites_for(default_role))

        self.connect_overwrites.clear()
        for target, overwrite in overwrites.items():
            if target == self.owner or (
                target != default_role and overwrite.connect is not True
            ):
                continue
            if isinstance(target, Object):
                if target.type is Role:
                    continue
                try:
                    target = await interaction.guild.fetch_member(target.id)
                except NotFound:
                    continue

            self.connect_overwrites[target] = overwrite.connect
            overwrite.connect = False
            await self.channel.set_permissions(target, overwrite=overwrite)

        button.disabled = True
        if isinstance(second_button := self.children[1], Button):
            second_button.disabled = False

        await interaction.response.edit_message(view=self)
        await interaction.followup.send(":lock: Channel locked.", ephemeral=True)

    @button(label="Unlock", style=ButtonStyle.green, disabled=True)
    async def unlock_channel(self, interaction: Interaction, button: Button) -> None:
        if interaction.guild is None:
            return

        for target, connect_permission in self.connect_overwrites.items():
            overwrite = self.channel.overwrites_for(target)
            overwrite.connect = connect_permission
            await self.channel.set_permissions(target, overwrite=overwrite)

        self.connect_overwrites.clear()
        button.disabled = True
        if isinstance(first_button := self.children[0], Button):
            first_button.disabled = False

        await interaction.response.edit_message(view=self)
        await interaction.followup.send(":unlock: Channel unlocked.", ephemeral=True)

    @button(label="Rename", style=ButtonStyle.primary)
    async def rename_channel(self, interaction: Interaction, button: Button) -> None:
        await interaction.response.send_modal(RenameModal(self.channel))


class RenameModal(Modal, title="Rename Channel"):
    name: TextInput = TextInput(
        label="New Name", placeholder="My Cool Channel", min_length=1, max_length=100
    )

    def __init__(self, channel: VoiceChannel):
        super().__init__()
        self.channel = channel

    async def on_submit(self, interaction: Interaction) -> None:
        await self.channel.edit(name=self.name.value)
        await interaction.response.send_message(
            f":white_check_mark: Renamed to **{self.name.value}**", ephemeral=True
        )


@app_commands.default_permissions(manage_channels=True)
class LobbyCog(
    commands.GroupCog,
    group_name="lobby",
    group_description="Dynamic voice lobby tools.",
):
    """Cog for dynamic voice channel creation and cleanup."""

    def __init__(self, bot: Sakamoto):
        self.bot = bot
        self.active_channels: set[int] = set()
        self.generators: dict[int, int] = {}  # guild_id -> channel_id
        self.control_views: dict[int, VoiceControlView] = {}

    def cog_unload(self):
        for view in self.control_views.values():
            view.stop()
        self.control_views.clear()

    async def cog_load(self):
        await self._init_db()
        await self._load_generators()
        await self._load_lobby_active()

    async def _init_db(self):
        makedirs(path.dirname(self.bot.db_path), exist_ok=True)
        async with connect(self.bot.db_path, isolation_level=None) as db:
            await db.execute("""
                CREATE TABLE IF NOT EXISTS lobby_generator (
                    guild_id INTEGER PRIMARY KEY,
                    channel_id INTEGER NOT NULL
                )
            """)
            await db.execute("""
                CREATE TABLE IF NOT EXISTS lobby_active (
                    channel_id INTEGER PRIMARY KEY
                )
            """)

    async def _load_generators(self):
        async with (
            connect(self.bot.db_path) as db,
            db.execute("SELECT guild_id, channel_id FROM lobby_generator") as cursor,
        ):
            self.generators = {row[0]: row[1] async for row in cursor}

    async def _load_lobby_active(self):
        async with (
            connect(self.bot.db_path) as db,
            db.execute("SELECT channel_id FROM lobby_active") as cursor,
        ):
            self.active_channels = {row[0] async for row in cursor}

    @commands.Cog.listener()
    async def on_ready(self):
        await self._cleanup_ghost_lobbies()

    async def _cleanup_ghost_lobbies(self):
        ghost_ids: set[int] = set()
        empty_channels: list[VoiceChannel | StageChannel] = []

        for channel_id in self.active_channels:
            if (channel := self.bot.get_channel(channel_id)) is None:
                ghost_ids.add(channel_id)
            elif (
                isinstance(channel, (VoiceChannel, StageChannel))
                and not channel.members
            ):
                empty_channels.append(channel)

        if ghost_ids:
            logger.info("Cleaning up %d ghost lobby channel(s).", len(ghost_ids))
            await self._remove_lobby_tracking(ghost_ids)

        if empty_channels:
            logger.info("Cleaning up %d empty lobby channel(s).", len(empty_channels))
            for channel in empty_channels:
                await self._delete_lobby(channel)

    async def _add_lobby_tracking(self, channel_id: int) -> None:
        async with connect(self.bot.db_path, isolation_level=None) as db:
            await db.execute(
                "INSERT INTO lobby_active (channel_id) VALUES (?)", (channel_id,)
            )
        self.active_channels.add(channel_id)

    async def _remove_lobby_tracking(self, channel_ids: set[int]) -> None:
        async with connect(self.bot.db_path) as db:
            await db.executemany(
                "DELETE FROM lobby_active WHERE channel_id = ?",
                [(channel_id,) for channel_id in channel_ids],
            )
            await db.commit()

        self.active_channels.difference_update(channel_ids)
        for channel_id in channel_ids:
            if view := self.control_views.pop(channel_id, None):
                view.stop()

    async def _save_generator(self, guild_id: int, channel_id: int):
        async with connect(self.bot.db_path, isolation_level=None) as db:
            await db.execute(
                "INSERT OR REPLACE INTO lobby_generator (guild_id, channel_id) VALUES (?, ?)",
                (guild_id, channel_id),
            )
        self.generators[guild_id] = channel_id

    async def _remove_generator(self, guild_id: int):
        async with connect(self.bot.db_path, isolation_level=None) as db:
            await db.execute(
                "DELETE FROM lobby_generator WHERE guild_id = ?", (guild_id,)
            )
        self.generators.pop(guild_id, None)

    @app_commands.command(
        name="set",
        description="Set or clear the voice channel that creates dynamic lobbies.",
    )
    @app_commands.describe(
        channel="The voice channel to use as a lobby generator. Leave empty to clear."
    )
    @app_commands.guild_only()
    @app_commands.checks.has_permissions(manage_channels=True)
    async def set_generator(
        self, interaction: Interaction, channel: VoiceChannel | None = None
    ) -> None:
        await interaction.response.defer(ephemeral=True)
        if (guild_id := interaction.guild_id) is None:
            return

        if channel is None:
            if guild_id not in self.generators:
                await interaction.followup.send(
                    ":x: No lobby generator is set for this server.", ephemeral=True
                )
                mark_app_command_failed(interaction)
                return
            await self._remove_generator(guild_id)
            await interaction.followup.send(
                ":white_check_mark: Lobby generator cleared.", ephemeral=True
            )
        else:
            await self._save_generator(guild_id, channel.id)
            await interaction.followup.send(
                f":white_check_mark: **{channel.name}** is now the lobby generator.",
                ephemeral=True,
            )

    @set_generator.error
    async def on_set_generator_error(
        self, interaction: Interaction, error: app_commands.AppCommandError
    ) -> None:
        if isinstance(error, app_commands.errors.MissingPermissions):
            msg = ":x: You need Manage Channels permissions to configure the lobby generator."
            if interaction.response.is_done():
                await interaction.followup.send(msg, ephemeral=True)
            else:
                await interaction.response.send_message(msg, ephemeral=True)
        else:
            logger.error("Unexpected error in set command: %s", error)

    @commands.Cog.listener()
    async def on_voice_state_update(
        self, member: Member, before: VoiceState, after: VoiceState
    ) -> None:
        if before.channel == after.channel:
            return

        if (
            before.channel
            and before.channel.id in self.active_channels
            and len(before.channel.members) == 0
        ):
            await self._delete_lobby(before.channel)

        if (
            not member.bot
            and after.channel
            and after.channel.id == self.generators.get(after.channel.guild.id)
        ):
            await self._create_lobby(member, after.channel)

    async def _create_lobby(
        self, member: Member, generator: VoiceChannel | StageChannel
    ) -> None:
        guild = member.guild
        overwrites = generator.overwrites
        overwrites.setdefault(member, PermissionOverwrite()).update(
            connect=True, move_members=True, manage_channels=True
        )

        new_channel = await guild.create_voice_channel(
            name=f"⏲️ {member.display_name}'s lobby",
            category=generator.category,
            overwrites=overwrites,
            reason=f"Dynamic channel for {member.display_name}",
        )

        try:
            await self._add_lobby_tracking(new_channel.id)
            await member.move_to(new_channel)
        except Exception as error:
            logger.error(
                "Failed to set up lobby for %s: %s", member.display_name, error
            )
            await self._delete_lobby(new_channel)
            return

        embed = Embed(
            title=":control_knobs: Voice Control",
            description=(
                f"Welcome to your temporary channel, {member.mention}.\n"
                "Use the buttons below to manage it."
            ),
            color=self.bot.color,
        )
        view = VoiceControlView(new_channel, member)
        try:
            await new_channel.send(embed=embed, view=view)
        except HTTPException:
            view.stop()
            logger.warning(
                "Could not send controls for lobby %s", new_channel.id, exc_info=True
            )
        else:
            if new_channel.id in self.active_channels:
                self.control_views[new_channel.id] = view
            else:
                view.stop()

    async def _delete_lobby(self, channel: VoiceChannel | StageChannel) -> None:
        try:
            await channel.delete(reason="Dynamic channel empty")
        except NotFound:
            pass
        except Exception as error:
            logger.error("Failed to delete lobby channel %s: %s", channel.id, error)
            return

        await self._remove_lobby_tracking({channel.id})


async def setup(bot: Sakamoto):
    """Add the LobbyCog to the bot."""
    await bot.add_cog(LobbyCog(bot))
