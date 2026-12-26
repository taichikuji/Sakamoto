import logging
from asyncio import (
    CancelledError,
    Future,
    TimerHandle,
    create_task,
    gather,
    get_running_loop,
    shield,
)
from time import perf_counter, time
from typing import TYPE_CHECKING, Any, cast
from urllib.parse import parse_qs, urlparse

from discord import (
    ButtonStyle,
    Embed,
    HTTPException,
    Interaction,
    Member,
    Message,
    app_commands,
)
from discord.abc import Messageable
from discord.ext import commands
from discord.ui import Button, View, button
from discord.utils import escape_markdown

from extensions.core.analytics import mark_app_command_failed

from ._audio_engine import QueueItem, get_audio_engine

if TYPE_CHECKING:
    from main import Sakamoto

logger = logging.getLogger(__name__)


def _youtube_dl(options: dict[str, Any]) -> Any:
    """Load yt-dlp only when a source lookup runs in the worker thread."""
    from yt_dlp import YoutubeDL

    return YoutubeDL(options)


class MusicControls(View):
    """Short-lived controls attached to a music queue message."""

    def __init__(self, cog: MusicCog, guild_id: int):
        super().__init__(timeout=10 * 60)
        self.cog = cog
        self.guild_id = guild_id
        self.message: Message | None = None

    def disable(self) -> None:
        for item in self.children:
            if isinstance(item, Button):
                item.disabled = True

    async def on_timeout(self) -> None:
        self.disable()
        if self.message:
            try:
                await self.message.edit(view=self)
            except HTTPException:
                pass

    @button(label="Pause / Resume", style=ButtonStyle.secondary)
    async def pause_or_resume(self, interaction: Interaction, _button: Button) -> None:
        if (
            voice_client := await self.cog.engine.ensure_user_in_same_voice_channel(
                interaction, self.guild_id
            )
        ) is None:
            return
        if voice_client.is_paused():
            voice_client.resume()
        elif voice_client.is_playing():
            voice_client.pause()
        else:
            await interaction.response.send_message(
                "Nothing is currently playing.", ephemeral=True
            )
            return
        await interaction.response.edit_message(
            embed=self.cog.queue_embed(self.guild_id), view=self
        )

    @button(label="Skip", style=ButtonStyle.secondary)
    async def skip(self, interaction: Interaction, _button: Button) -> None:
        current, _ = self.cog.engine.queue_snapshot(self.guild_id)
        if await MusicCog.skip.callback(self.cog, interaction):
            await self.refresh_message(interaction, skipped=current)

    @button(label="Shuffle", style=ButtonStyle.secondary)
    async def shuffle(self, interaction: Interaction, _button: Button) -> None:
        if (
            await self.cog.engine.ensure_user_in_same_voice_channel(
                interaction, self.guild_id
            )
            is None
        ):
            return
        if not self.cog.engine.shuffle_queue(self.guild_id):
            await interaction.response.send_message(
                "The music queue is empty.", ephemeral=True
            )
            return
        await interaction.response.edit_message(
            embed=self.cog.queue_embed(self.guild_id), view=self
        )

    @button(label="Stop & disconnect", style=ButtonStyle.danger)
    async def stop_playback(self, interaction: Interaction, _button: Button) -> None:
        if await MusicCog.stop.callback(self.cog, interaction):
            self.disable()
            self.stop()
            await self.refresh_message(interaction)

    async def refresh_message(
        self, interaction: Interaction, *, skipped: QueueItem | None = None
    ) -> None:
        if interaction.message:
            try:
                await interaction.message.edit(
                    embed=self.cog.queue_embed(self.guild_id, skipped=skipped),
                    view=self,
                )
            except HTTPException:
                pass


class MusicCog(commands.Cog):
    """Cog for music playback and shared audio controls."""

    def __init__(self, bot: Sakamoto):
        self.bot = bot
        self.engine = get_audio_engine(bot)
        self.source_cache: dict[str, tuple[float, dict]] = {}
        self.source_lookups: dict[str, Future[dict]] = {}
        self.cache_expiry: TimerHandle | None = None
        self.cache_enabled = True

    async def interaction_check(self, interaction: Interaction) -> bool:
        if interaction.guild_id is not None:
            return True
        await interaction.response.send_message(
            ":x: Could not determine guild ID.", ephemeral=True
        )
        return False

    async def play_query_autocomplete(
        self, _interaction: Interaction, current: str
    ) -> list[app_commands.Choice[str]]:
        if len(query := current.strip()) < 2:
            return []
        if (session := self.bot.session) is None:
            return []
        try:
            async with session.get(
                "https://suggestqueries.google.com/complete/search",
                params={"client": "firefox", "ds": "yt", "q": query},
            ) as r:
                return [
                    app_commands.Choice(name=s[:100], value=s[:100])
                    for s in (await r.json(content_type=None))[1][:5]
                ]
        except Exception as error:
            logger.error("Autocomplete failed for query '%s': %s", query, error)
            return []

    @app_commands.command(
        name="play", description="Play a song or audio. Provide a search term or URL."
    )
    @app_commands.describe(query="YouTube search term or supported audio URL.")
    @app_commands.autocomplete(query=play_query_autocomplete)
    async def play(self, interaction: Interaction, query: str):
        if not query:
            await interaction.response.send_message(
                ":x: You must provide a search term or URL.", ephemeral=True
            )
            mark_app_command_failed(interaction)
            return

        guild_id = interaction.guild_id
        assert guild_id is not None
        if not isinstance(user := interaction.user, Member):
            await interaction.response.send_message(
                ":x: This command can only be used in a server.", ephemeral=True
            )
            mark_app_command_failed(interaction)
            return

        voice_channel = user.voice.channel if user.voice else None
        if voice_channel is None:
            await interaction.response.send_message(
                ":x: You need to be in a voice channel to use this command.",
                ephemeral=True,
            )
            mark_app_command_failed(interaction)
            return

        channel = interaction.channel
        if channel is None or not hasattr(channel, "send"):
            await interaction.response.send_message(
                ":x: This command must be used in a text channel.", ephemeral=True
            )
            mark_app_command_failed(interaction)
            return

        if error := self.engine.play_request_error(guild_id, voice_channel):
            await interaction.response.send_message(error, ephemeral=True)
            mark_app_command_failed(interaction)
            return

        await interaction.response.defer()
        session = None

        async def reserve_session() -> None:
            nonlocal session
            if await self.engine.get_or_connect_voice_client(
                guild_id, voice_channel, interaction
            ):
                session = self.engine.sessions[guild_id]
                session.pending_requests += 1

        try:
            # Start both network operations together and reserve the voice session
            # as soon as the connection is available.
            connection, info = await gather(
                reserve_session(), self.resolve_source(query), return_exceptions=True
            )
            if isinstance(connection, Exception):
                raise connection
            if session is None:
                mark_app_command_failed(interaction)
                return
            if not user.voice or user.voice.channel != voice_channel:
                await interaction.followup.send(
                    ":x: You changed voice channels. Try the command again.",
                    ephemeral=True,
                )
                mark_app_command_failed(interaction)
                return
            if self.engine.sessions.get(guild_id) is not session:
                await interaction.followup.send(
                    ":x: The voice session ended. Try the command again.",
                    ephemeral=True,
                )
                mark_app_command_failed(interaction)
                return
            if error := self.engine.play_request_error(guild_id, voice_channel):
                await interaction.followup.send(error, ephemeral=True)
                mark_app_command_failed(interaction)
                return
            if isinstance(info, Exception):
                raise info

            if self._is_url(query) and info.get("_type") in ["playlist", "multi_video"]:
                entries = list(info.get("entries") or [])
                if not entries:
                    raise ValueError("The playlist is empty or private.")

                if await self.engine.enqueue_playlist(
                    guild_id=guild_id,
                    items=self.playlist_items(entries),
                    followup=interaction.followup.send,
                ):
                    self.engine.set_command_channel(
                        guild_id, cast(Messageable, channel)
                    )
                else:
                    mark_app_command_failed(interaction)
                return

            if await self.engine.enqueue_or_play(
                guild_id,
                self.queue_item(self._first_track(info), requested_url=query),
                followup=interaction.followup.send,
            ):
                self.engine.set_command_channel(guild_id, cast(Messageable, channel))
            else:
                mark_app_command_failed(interaction)

        except Exception:
            logger.exception("Failed to retrieve audio in guild %s", guild_id)
            await interaction.followup.send(
                ":x: Failed to retrieve audio.", ephemeral=True
            )
            mark_app_command_failed(interaction)
        finally:
            if session is not None:
                session.pending_requests -= 1
                await self.engine.disconnect_idle(guild_id, session.voice_client)

    def search_source(self, query: str) -> dict:
        """Resolve one complete result, or a flat playlist."""
        is_url = self._is_url(query)
        options: dict[str, Any] = {
            "format": "ba[acodec=opus]/ba[ext=m4a]/bestaudio/best",
            "quiet": True,
            "no_warnings": True,
            "source_address": "0.0.0.0",
            # Enable only after restoring QuickJS and yt-dlp-ejs in the image.
            # "js_runtimes": {"quickjs": {}},
            "extract_flat": "in_playlist" if is_url else False,
            "noplaylist": not is_url,
            "playlistend": 50,
        }
        with _youtube_dl(options) as youtube_dl_client:
            info = cast(
                dict,
                youtube_dl_client.extract_info(
                    query if is_url else f"ytsearch1:{query}", download=False
                ),
            )
        if not info or (not is_url and "entries" in info and not info["entries"]):
            raise ValueError("No results found.")
        return self._playback_metadata(info)

    @staticmethod
    def _playback_metadata(info: dict) -> dict:
        """Retain only fields used to build queue entries and refresh streams."""
        fields = (
            "_type",
            "id",
            "extractor_key",
            "webpage_url",
            "original_url",
            "url",
            "title",
            "duration",
            "duration_string",
            "acodec",
            "format_id",
        )
        result = {key: info[key] for key in fields if key in info}
        if "entries" in info:
            result["entries"] = [
                MusicCog._playback_metadata(entry)
                for entry in info.get("entries") or []
                if entry
            ]
        return result

    async def resolve_source(self, query: str) -> dict:
        """Reuse yt-dlp results until their signed stream URL expires."""
        is_url = self._is_url(query)
        key = query.strip() if is_url else query.strip().casefold()
        if (cached := self.source_cache.get(key)) and cached[0] > time():
            return cached[1]

        if (lookup := self.source_lookups.get(key)) is None:
            lookup = create_task(self._lookup_source(query, key, is_url))
            self.source_lookups[key] = lookup

            def finished(task):
                self.source_lookups.pop(key, None)
                if not task.cancelled():
                    task.exception()  # Observe failures even if all callers cancelled.

            lookup.add_done_callback(finished)
        return await shield(lookup)

    async def _lookup_source(self, query: str, key: str, is_url: bool) -> dict:
        started = perf_counter()
        outcome = "failed"
        try:
            info = await get_running_loop().run_in_executor(
                None, self.search_source, query
            )
            outcome = "ok"
        except CancelledError:
            outcome = "cancelled"
            raise
        finally:
            logger.info(
                "music_source_lookup outcome=%s elapsed_ms=%.0f",
                outcome,
                (perf_counter() - started) * 1000,
            )
        is_playlist = is_url and info.get("_type") in [
            "playlist",
            "multi_video",
        ]
        expires_at = time() + 15 * 60
        if not is_playlist and (stream_url := self._first_track(info).get("url")):
            expires_at = self.stream_valid_until(stream_url)

        if self.cache_enabled and expires_at > time():
            self.source_cache[key] = (expires_at, info)
            if not is_playlist:
                track_info = self._first_track(info)
                if source_url := self._source_url(track_info, requested_url=query):
                    self.source_cache[source_url] = (expires_at, track_info)
            self._expire_sources()
        return info

    def _expire_sources(self) -> None:
        if self.cache_expiry is not None:
            self.cache_expiry.cancel()
            self.cache_expiry = None
        now = time()
        self.source_cache = {
            key: value for key, value in self.source_cache.items() if value[0] > now
        }
        while len(self.source_cache) > 256:
            self.source_cache.pop(next(iter(self.source_cache)))
        if self.source_cache:
            delay = min(value[0] for value in self.source_cache.values()) - now
            self.cache_expiry = get_running_loop().call_later(
                delay, self._expire_sources
            )

    async def refresh_stream(self, source_url: str) -> tuple[str | None, bool]:
        info = await self.resolve_source(source_url)
        item = self.queue_item(self._first_track(info), requested_url=source_url)
        return item.stream_url, item.copy_opus

    def stream_valid_until(self, stream_url: str) -> float:
        raw_expiry = (parse_qs(urlparse(stream_url).query).get("expire") or [None])[0]
        try:
            expires_at = float(raw_expiry or "")
        except TypeError, ValueError:
            expires_at = time() + 30 * 60
        return expires_at - 60

    @staticmethod
    def _is_url(query: str) -> bool:
        parsed = urlparse(query.strip())
        return parsed.scheme in {"http", "https"} and bool(parsed.netloc)

    @staticmethod
    def _first_track(info: dict) -> dict:
        if "entries" not in info:
            return info
        if not (
            track := next((entry for entry in info.get("entries") or [] if entry), None)
        ):
            raise ValueError("No results found.")
        return track

    @staticmethod
    def _source_url(track_info: dict, requested_url: str | None = None) -> str | None:
        if webpage_url := track_info.get("webpage_url"):
            return webpage_url
        if original_url := track_info.get("original_url"):
            return original_url
        if track_info.get("extractor_key") in {
            "Youtube",
            "YoutubeSearch",
        } and track_info.get("id"):
            return f"https://www.youtube.com/watch?v={track_info['id']}"
        if requested_url and MusicCog._is_url(requested_url):
            return requested_url.strip()
        url = track_info.get("url")
        return url if isinstance(url, str) else None

    @staticmethod
    def _format_duration(value) -> str:
        if not isinstance(value, (int, float)):
            return "N/A"
        minutes, seconds = divmod(int(value), 60)
        hours, minutes = divmod(minutes, 60)
        return (
            f"{hours}:{minutes:02d}:{seconds:02d}"
            if hours
            else f"{minutes}:{seconds:02d}"
        )

    def queue_item(
        self, track_info: dict, requested_url: str | None = None
    ) -> QueueItem:
        if not (source_url := self._source_url(track_info, requested_url)):
            raise ValueError("No source URL found.")
        return QueueItem(
            source_url=source_url,
            title=track_info.get("title", "Unknown Title"),
            duration=track_info.get("duration_string")
            or self._format_duration(track_info.get("duration")),
            stream_url=track_info.get("url"),
            refresh_stream=self.refresh_stream,
            # Other Opus formats may use packets longer than Discord's 20 ms.
            copy_opus=(
                track_info.get("extractor_key") == "Youtube"
                and track_info.get("format_id") == "251"
                and track_info.get("acodec") == "opus"
            ),
        )

    def playlist_items(self, entries: list[dict]) -> list[QueueItem]:
        items = []
        for entry in entries:
            try:
                item = self.queue_item(entry)
                item.stream_url = None
                items.append(item)
            except ValueError:
                continue
        return items

    def cog_unload(self) -> None:
        # In-flight lookups and queued tracks must not refill an unloaded cache.
        self.cache_enabled = False
        self.source_cache.clear()
        if self.cache_expiry is not None:
            self.cache_expiry.cancel()
            self.cache_expiry = None

    @app_commands.command(
        name="stop", description="Stop the currently playing audio and disconnect."
    )
    async def stop(self, interaction: Interaction) -> bool:
        guild_id = interaction.guild_id
        assert guild_id is not None
        if (
            await self.engine.ensure_user_in_same_voice_channel(interaction, guild_id)
            is None
        ):
            mark_app_command_failed(interaction)
            return False
        await self.engine.disconnect_and_cleanup(guild_id)
        await interaction.response.send_message(
            ":stop_button: Stopped and disconnected."
        )
        return True

    @app_commands.command(
        name="queue",
        description="Show the current music queue, up to 10 items.",
    )
    async def queue(self, interaction: Interaction):
        guild_id = interaction.guild_id
        assert guild_id is not None
        current, queued = self.engine.queue_snapshot(guild_id)
        if not current and not queued:
            await interaction.response.send_message("The music queue is empty.")
            mark_app_command_failed(interaction)
            return

        view = MusicControls(self, guild_id)
        await interaction.response.send_message(
            embed=self.queue_embed(guild_id), view=view
        )
        view.message = await interaction.original_response()

    def queue_embed(self, guild_id: int, *, skipped: QueueItem | None = None) -> Embed:
        max_display = 10
        current, queued = self.engine.queue_snapshot(guild_id)
        session = self.engine.sessions.get(guild_id)
        paused = bool(session and session.voice_client.is_paused())
        sections = []
        if current is not None and current is skipped:
            sections.append("Current track skipped.")
        elif current:
            heading = "Paused" if paused else "Now Playing"
            sections.append(
                f"**{heading}**\n"
                f"[{escape_markdown(current.title[:100], as_needed=True)}]"
                f"({current.source_url}) "
                f"[`{current.duration}`]"
            )
        if queued:
            sections.append(
                "**Up Next**\n"
                + "\n".join(
                    f"`{i}.` {escape_markdown(item.title[:100], as_needed=True)} "
                    f"[`{item.duration}`]"
                    for i, item in enumerate(queued[:max_display], start=1)
                )
            )
        embed = Embed(
            title="Music queue",
            description="\n\n".join(sections) or "The music queue is empty.",
            color=self.bot.color,
        )
        queued_count = len(queued)
        footer = f"{queued_count} track{'s' if queued_count != 1 else ''} queued"
        if queued_count > max_display:
            footer += f" • {queued_count - max_display} not shown"
        embed.set_footer(text=f"{footer} · Snapshot; buttons control live playback")
        return embed

    @app_commands.command(
        name="skip",
        description="Skip the current song, or multiple songs if specified.",
    )
    @app_commands.describe(amount="The amount of songs to skip (defaults to 1).")
    async def skip(
        self, interaction: Interaction, amount: app_commands.Range[int, 1] = 1
    ) -> bool:
        guild_id = interaction.guild_id
        assert guild_id is not None
        if (
            voice_client := await self.engine.ensure_user_in_same_voice_channel(
                interaction, guild_id
            )
        ) is None:
            mark_app_command_failed(interaction)
            return False

        if not voice_client.is_playing() and not voice_client.is_paused():
            await interaction.response.send_message(
                ":x: Nothing is currently playing.", ephemeral=True
            )
            mark_app_command_failed(interaction)
            return False

        queue_length = self.engine.queued_count(guild_id)

        if amount > queue_length + 1:
            await interaction.response.send_message(
                f":x: You can skip up to {queue_length + 1} tracks, "
                "including the current one.",
                ephemeral=True,
            )
            mark_app_command_failed(interaction)
            return False
        self.engine.skip_tracks(guild_id, amount)

        message = (
            ":track_next: Skipped."
            if amount == 1
            else f":track_next: Skipped {amount} songs."
        )
        await interaction.response.send_message(message)
        return True


async def setup(bot: Sakamoto):
    """Add the MusicCog to the bot."""
    await bot.add_cog(MusicCog(bot))
