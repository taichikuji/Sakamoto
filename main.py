import logging
import time
from os import environ
from pathlib import Path

from aiohttp import ClientSession
from discord import (
    Activity,
    ActivityType,
    HTTPException,
    Intents,
    Interaction,
    app_commands,
)
from discord.ext import commands, tasks
from discord.utils import setup_logging

setup_logging()
logger = logging.getLogger("Sakamoto")

if not (TOKEN := environ.get("TOKEN")):
    raise OSError("TOKEN environment variable not set")


class SakamotoCommandTree(app_commands.CommandTree):
    """Reject DM interactions and dispatch failures without delay."""

    async def interaction_check(self, interaction: Interaction, /) -> bool:
        return interaction.guild_id is not None

    async def on_error(
        self, interaction: Interaction, error: app_commands.AppCommandError, /
    ) -> None:
        if command := interaction.command:
            self.client.dispatch("app_command_failure", interaction, command)
        await super().on_error(interaction, error)
        if command is not None and command._has_any_error_handlers():
            return

        message = ":x: Something went wrong running this command. Please try again."
        try:
            if interaction.response.is_done():
                await interaction.followup.send(message, ephemeral=True)
            else:
                await interaction.response.send_message(message, ephemeral=True)
        except HTTPException:
            logger.warning("Could not send command error response", exc_info=True)


class Sakamoto(commands.Bot):
    """Discord bot with shared application resources."""

    def __init__(self):
        intents = Intents.default()
        intents.message_content = True
        super().__init__(
            description="You thought all I say is meow?",
            command_prefix=commands.when_mentioned,
            case_insensitive=True,
            help_command=None,
            allowed_contexts=app_commands.AppCommandContext(guild=True),
            intents=intents,
            max_messages=None,  # New-message listeners do not use message history.
            tree_cls=SakamotoCommandTree,
        )
        self.started_at = time.monotonic()
        self.session: ClientSession | None = None
        self.color = 0xFF3351
        self.db_path = "data/sakamoto.sqlite"
        self.health_file = (
            Path(path) if (path := environ.get("SAKAMOTO_HEALTH_FILE")) else None
        )
        self._gateway_ready = False
        self._closing = False

    def _update_health(self) -> None:
        if self.health_file is None:
            return
        try:
            if self._gateway_ready and self.is_ready() and not self._closing:
                self.health_file.touch()
            else:
                self.health_file.unlink(missing_ok=True)
        except OSError:
            logger.warning("Could not update gateway health marker", exc_info=True)

    @tasks.loop(seconds=15)
    async def _health_heartbeat(self) -> None:
        self._update_health()

    async def setup_hook(self):
        self.session = ClientSession()
        if self.health_file is not None:
            self._update_health()
            self._health_heartbeat.start()

        for ext in Path("extensions").rglob("*.py"):
            if ext.name.startswith("_"):
                continue
            module = ".".join(ext.with_suffix("").parts)
            try:
                await self.load_extension(module)
                logger.info("Loaded %s", module)
            except Exception as e:
                # Catches ExtensionFailed (like in steam.py), ImportErrors, etc.
                logger.error("Failed to load %s: %s", module, e)

    async def on_ready(self):
        """Set the bot presence after connecting to Discord."""
        self._gateway_ready = True
        self._update_health()
        assert self.user is not None, "self.user is None in on_ready!"
        display = Activity(
            name="Use /help to view all commands!", type=ActivityType.listening
        )
        await self.change_presence(activity=display)
        logger.info("I am online! - %s %s", self.user.name, self.user.id)

    async def on_resumed(self):
        self._gateway_ready = True
        self._update_health()

    async def on_disconnect(self):
        self._gateway_ready = False
        self._update_health()

    async def close(self):
        self._closing = True
        self._health_heartbeat.cancel()
        self._gateway_ready = False
        self._update_health()
        try:
            if self.session:
                await self.session.close()
        finally:
            await super().close()
        logger.info("Session closed!")


if __name__ == "__main__":
    logger.info("Starting Sakamoto...")
    Sakamoto().run(TOKEN, log_handler=None)
