import logging
from asyncio import run_coroutine_threadsafe
from collections import deque
from collections.abc import Awaitable, Callable
from dataclasses import dataclass, field
from random import shuffle
from time import perf_counter
from typing import TYPE_CHECKING

from discord import (
    AllowedMentions,
    FFmpegOpusAudio,
    Interaction,
    Member,
    StageChannel,
    VoiceChannel,
    VoiceClient,
    VoiceState,
)
from discord.abc import Messageable
from discord.utils import escape_markdown

if TYPE_CHECKING:
    from main import Sakamoto

logger = logging.getLogger(__name__)

StreamResolver = Callable[[str], Awaitable[tuple[str | None, bool]]]


@dataclass
class QueueItem:
    source_url: str
    title: str
    duration: str
    stream_url: str | None = None
    refresh_stream: StreamResolver | None = None
    copy_opus: bool = False


@dataclass
class PlaybackSession:
    """All playback state owned by one guild."""

    voice_client: VoiceClient
    queue: deque[QueueItem] = field(default_factory=deque)
    current: QueueItem | None = None
    command_channel: Messageable | None = None
    playback_id: int = 0
    pending_requests: int = 0


class AudioEngine:
    """Shared voice, queue, and playback behavior."""

    def __init__(self, bot: Sakamoto):
        self.bot = bot
        self.sessions: dict[int, PlaybackSession] = {}

    def is_connected(self, guild_id: int) -> bool:
        session = self.sessions.get(guild_id)
        return bool(session and session.voice_client.is_connected())

    def play_request_error(
        self, guild_id: int, voice_channel: VoiceChannel | StageChannel
    ) -> str | None:
        """Reject known conflicts before starting a source lookup."""
        if (
            session := self.sessions.get(guild_id)
        ) and session.voice_client.is_connected():
            channel = session.voice_client.channel
            if channel is not None and channel != voice_channel:
                return ":x: I am already playing in another voice channel."
            if len(session.queue) >= 50:
                return ":x: Queue is full (50 items)."
        return None

    def set_command_channel(self, guild_id: int, channel: Messageable) -> None:
        if session := self.sessions.get(guild_id):
            session.command_channel = channel

    def queue_snapshot(
        self, guild_id: int
    ) -> tuple[QueueItem | None, tuple[QueueItem, ...]]:
        if not (session := self.sessions.get(guild_id)):
            return None, ()
        return session.current, tuple(session.queue)

    def queued_count(self, guild_id: int) -> int:
        session = self.sessions.get(guild_id)
        return len(session.queue) if session else 0

    def skip_tracks(self, guild_id: int, amount: int) -> bool:
        session = self.sessions.get(guild_id)
        if not session or amount < 1 or amount > len(session.queue) + 1:
            return False
        for _ in range(amount - 1):
            session.queue.popleft()
        session.voice_client.stop()
        return True

    def shuffle_queue(self, guild_id: int) -> bool:
        if not (session := self.sessions.get(guild_id)) or not session.queue:
            return False
        items = list(session.queue)
        shuffle(items)
        session.queue.clear()
        session.queue.extend(items)
        return True

    async def enqueue_or_play(
        self,
        guild_id: int,
        item: QueueItem,
        followup,
        *,
        now_playing_message: str | None = None,
        queue_message: str | None = None,
    ) -> bool:
        session = self.sessions.get(guild_id)
        if session is None or not session.voice_client.is_connected():
            await followup(
                ":x: The bot is not connected to a voice channel.", ephemeral=True
            )
            return False

        voice_client = session.voice_client
        title = escape_markdown(item.title)
        if (
            session.current
            or voice_client.is_playing()
            or voice_client.is_paused()
            or session.queue
        ):
            if len(session.queue) >= 50:
                await followup(":x: Queue is full (50 items).", ephemeral=True)
                return False

            if item.duration != "LIVE":
                item.stream_url = None
            session.queue.append(item)
            await followup(
                queue_message
                or f":ballot_box_with_check: Added to queue: **{title}** [{item.duration}]",
                allowed_mentions=AllowedMentions.none(),
            )
            return True

        if await self.play_song(guild_id, item):
            await followup(
                now_playing_message
                or f":notes: Now playing: **{title}** [{item.duration}]",
                allowed_mentions=AllowedMentions.none(),
            )
            return True
        else:
            await followup(":x: Failed to start playback.", ephemeral=True)
            return False

    async def enqueue_playlist(
        self,
        guild_id: int,
        items: list[QueueItem],
        followup,
    ) -> bool:
        session = self.sessions.get(guild_id)
        if session is None or not session.voice_client.is_connected():
            await followup(
                ":x: The bot is not connected to a voice channel.", ephemeral=True
            )
            return False

        available_slots = 50 - len(session.queue)
        if available_slots <= 0:
            await followup(":x: Queue is full (50 items).", ephemeral=True)
            return False

        added_items = items[:available_slots]
        if not added_items:
            await followup(
                ":x: The playlist contains no playable tracks.", ephemeral=True
            )
            return False

        session.queue.extend(added_items)
        voice_client = session.voice_client
        if (
            session.current is None
            and not voice_client.is_playing()
            and not voice_client.is_paused()
        ):
            first = session.queue.popleft()
            if await self.play_song(guild_id, first):
                title = escape_markdown(first.title)
                await followup(
                    f":notes: Started playlist. Now playing: **{title}**\n"
                    f":ballot_box_with_check: Added {len(added_items) - 1} tracks to the queue.",
                    allowed_mentions=AllowedMentions.none(),
                )
                return True
            else:
                await followup(":x: Failed to start playlist playback.", ephemeral=True)
                return False
        else:
            await followup(
                f":ballot_box_with_check: Added **{len(added_items)}** tracks "
                "from the playlist to the queue."
            )
            return True

    async def get_or_connect_voice_client(
        self,
        guild_id: int,
        user_voice_channel: VoiceChannel | StageChannel,
        interaction: Interaction,
    ) -> VoiceClient | None:
        session = self.sessions.get(guild_id)
        voice_client = session.voice_client if session else None
        if voice_client is None or not voice_client.is_connected():
            try:
                voice_client = await user_voice_channel.connect(self_deaf=True)
                self.sessions[guild_id] = PlaybackSession(voice_client)
            except Exception as error:
                await interaction.followup.send(
                    f":x: Failed to connect to the voice channel. Error: {error}",
                    ephemeral=True,
                )
                return None
        elif voice_client.channel and voice_client.channel != user_voice_channel:
            await interaction.followup.send(
                ":x: I am already playing in another voice channel.", ephemeral=True
            )
            return None

        return voice_client

    async def play_next_track_and_announce(
        self, guild_id: int, item: QueueItem
    ) -> None:
        started = perf_counter()
        if not await self.play_song(guild_id, item):
            return
        logger.info(
            "queue_transition_started guild=%s elapsed_ms=%.0f",
            guild_id,
            (perf_counter() - started) * 1000,
        )

        session = self.sessions.get(guild_id)
        if session and session.command_channel:
            try:
                title = escape_markdown(item.title)
                if item.duration == "LIVE":
                    await session.command_channel.send(
                        f":radio: Playing **{title}** on Radio Garden",
                        allowed_mentions=AllowedMentions.none(),
                    )
                else:
                    await session.command_channel.send(
                        f":notes: Now playing: **{title}** [{item.duration}]",
                        allowed_mentions=AllowedMentions.none(),
                    )
            except Exception as error:
                logger.warning(
                    "Failed to send now-playing message in guild %s: %s",
                    guild_id,
                    error,
                )

    async def ensure_user_in_same_voice_channel(
        self, interaction: Interaction, guild_id: int
    ) -> VoiceClient | None:
        if not isinstance(user := interaction.user, Member):
            await interaction.response.send_message(
                ":x: This command can only be used in a server.", ephemeral=True
            )
            return None

        if not user.voice or not user.voice.channel:
            await interaction.response.send_message(
                ":x: You need to be in a voice channel to use this command.",
                ephemeral=True,
            )
            return None

        session = self.sessions.get(guild_id)
        voice_client = session.voice_client if session else None
        if (
            voice_client is None
            or not voice_client.is_connected()
            or voice_client.channel is None
        ):
            await interaction.response.send_message(
                ":x: The bot is not connected to a voice channel.", ephemeral=True
            )
            return None

        if user.voice.channel != voice_client.channel:
            await interaction.response.send_message(
                ":x: You must be in the same voice channel as the bot to use this command.",
                ephemeral=True,
            )
            return None

        return voice_client

    async def play_song(self, guild_id: int, item: QueueItem) -> bool:
        session = self.sessions.get(guild_id)
        if session is None or not session.voice_client.is_connected():
            logger.warning(
                "Voice client disappeared before playback in guild %s", guild_id
            )
            await self.disconnect_and_cleanup(guild_id)
            return False

        session.playback_id += 1
        playback_id = session.playback_id
        session.current = item
        stream_url, copy_opus = item.stream_url, item.copy_opus
        if not stream_url and item.refresh_stream is not None:
            try:
                stream_url, copy_opus = await item.refresh_stream(item.source_url)
            except Exception as error:
                logger.error("Could not refresh URL for %s: %s", item.title, error)
                await self.play_next(guild_id, session, playback_id, error)
                return False

        if (
            self.sessions.get(guild_id) is not session
            or session.playback_id != playback_id
        ):
            return False

        if not stream_url:
            logger.error("No playable stream URL found for %s", item.title)
            await self.play_next(guild_id, session, playback_id)
            return False

        if not session.voice_client.is_connected():
            logger.warning(
                "Voice client disappeared before playback in guild %s", guild_id
            )
            await self.disconnect_and_cleanup(guild_id)
            return False

        source = None
        try:
            source = FFmpegOpusAudio(
                stream_url,
                codec="copy" if copy_opus else None,
                before_options=(
                    "-reconnect 1 -reconnect_streamed 1 -reconnect_delay_max 5 "
                    "-analyzeduration 10M -probesize 10M -err_detect ignore_err"
                ),
                options="-vn",
            )

            def after(error):
                if not self.bot.loop.is_closed():
                    run_coroutine_threadsafe(
                        self.play_next(guild_id, session, playback_id, error),
                        self.bot.loop,
                    )

            session.voice_client.play(source, after=after)
            return True
        except Exception as error:
            if source is not None:
                source.cleanup()
            logger.error("Playback failed to start in guild %s: %s", guild_id, error)
            await self.play_next(guild_id, session, playback_id, error)
            return False

    async def disconnect_idle(self, guild_id: int, voice_client: VoiceClient) -> None:
        session = self.sessions.get(guild_id)
        if (
            session is not None
            and session.voice_client is voice_client
            and not session.pending_requests
            and session.current is None
            and not session.queue
        ):
            await self.disconnect_and_cleanup(guild_id)

    async def disconnect_and_cleanup(self, guild_id: int) -> None:
        if session := self.sessions.pop(guild_id, None):
            session.queue.clear()
            session.current = None
            session.command_channel = None
            try:
                if session.voice_client.is_connected():
                    await session.voice_client.disconnect()
                else:
                    session.voice_client.stop()
            except Exception as error:
                logger.error(
                    "Error during disconnect for guild %s: %s", guild_id, error
                )

    async def play_next(
        self, guild_id: int, session: PlaybackSession, playback_id: int, error=None
    ) -> None:
        # Audio callbacks can arrive after stop, reconnect, or another track starts.
        if (
            self.sessions.get(guild_id) is not session
            or session.playback_id != playback_id
        ):
            return
        session.playback_id += 1
        if error:
            logger.error("Player error for guild %s: %s", guild_id, error)

        if not session.voice_client.is_connected():
            await self.disconnect_and_cleanup(guild_id)
            return

        if session.queue:
            item = session.queue.popleft()
            await self.play_next_track_and_announce(guild_id, item)
            return

        session.current = None
        await self.disconnect_idle(guild_id, session.voice_client)

    async def handle_voice_state_update(
        self, member: Member, before: VoiceState, after: VoiceState
    ) -> None:
        guild_id = member.guild.id
        session = self.sessions.get(guild_id)
        if session is None:
            return

        voice_client = session.voice_client
        if not voice_client.is_connected() or not voice_client.channel:
            await self.disconnect_and_cleanup(guild_id)
            return

        if self.bot.user and member.id == self.bot.user.id:
            if after.channel and len(after.channel.members) == 1:
                await self.disconnect_and_cleanup(guild_id)
            return

        if (
            before.channel == voice_client.channel
            and after.channel != voice_client.channel
            and len(voice_client.channel.members) == 1
            and voice_client.channel.members[0] == self.bot.user
        ):
            await self.disconnect_and_cleanup(guild_id)


def get_audio_engine(bot: Sakamoto) -> AudioEngine:
    if (engine := getattr(bot, "_audio_engine", None)) is None:
        engine = AudioEngine(bot)
        bot._audio_engine = engine
        bot.add_listener(engine.handle_voice_state_update, "on_voice_state_update")
    return engine
