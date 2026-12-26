import asyncio
import logging
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest
from discord import Member, VoiceClient

from extensions.audio import _audio_engine, music


@pytest.mark.asyncio
async def test_play_queues_the_next_song_and_stop_disconnects(monkeypatch, caplog):
    caplog.set_level(logging.INFO)
    voice = Mock(spec=VoiceClient)
    voice.is_connected.return_value = True
    voice.is_paused.return_value = False
    voice.is_playing.return_value = False
    voice.channel = SimpleNamespace(connect=AsyncMock(return_value=voice))

    next_song_announced = asyncio.Event()
    text_channel = SimpleNamespace(
        send=AsyncMock(side_effect=lambda *_args, **_kwargs: next_song_announced.set())
    )
    interaction = SimpleNamespace(
        guild_id=1,
        user=Mock(spec=Member, voice=SimpleNamespace(channel=voice.channel)),
        channel=text_channel,
        response=SimpleNamespace(defer=AsyncMock(), send_message=AsyncMock()),
        followup=SimpleNamespace(send=AsyncMock()),
        original_response=AsyncMock(),
    )
    bot = SimpleNamespace(loop=asyncio.get_running_loop(), add_listener=Mock(), color=0)
    cog = music.MusicCog(bot)

    tracks = {
        "First song": {
            "title": "First song",
            "webpage_url": "https://example.test/first",
            "url": "https://streams.example.test/first",
            "extractor_key": "Youtube",
            "format_id": "251",
            "acodec": "opus",
        },
        "Second song": {
            "title": "Second song",
            "webpage_url": "https://example.test/second",
            "url": "https://streams.example.test/second",
            "acodec": "aac",
        },
    }
    monkeypatch.setattr(cog, "search_source", tracks.__getitem__)
    source = Mock()
    monkeypatch.setattr(_audio_engine, "FFmpegOpusAudio", source)

    try:
        await cog.play.callback(cog, interaction, "First song")
        voice.channel.connect.assert_awaited_once_with(self_deaf=True)
        voice.play.assert_called_once()
        assert source.call_args.args == (tracks["First song"]["url"],)
        assert source.call_args.kwargs["codec"] == "copy"
        after_first_song = voice.play.call_args.kwargs["after"]

        await cog.play.callback(cog, interaction, "Second song")
        voice.play.assert_called_once()
        voice.channel.connect.assert_awaited_once()

        await cog.queue.callback(cog, interaction)
        queue = interaction.response.send_message.call_args.kwargs["embed"].description
        assert (
            queue.index("First song")
            < queue.index("Up Next")
            < queue.index("Second song")
        )

        after_first_song(None)
        await asyncio.wait_for(next_song_announced.wait(), timeout=2)
        assert voice.play.call_count == 2
        assert source.call_args.args == (tracks["Second song"]["url"],)
        assert source.call_args.kwargs["codec"] is None
        lookups = [
            record
            for record in caplog.records
            if "music_source_lookup" in record.message
        ]
        transitions = [
            record
            for record in caplog.records
            if "queue_transition_started" in record.message
        ]
        assert len(lookups) == 2  # Cached queue refresh performs no extraction.
        assert all("outcome=ok" in record.message for record in lookups)
        assert len(transitions) == 1
        assert all(
            "example.test" not in record.message for record in lookups + transitions
        )

        await cog.stop.callback(cog, interaction)
        voice.disconnect.assert_awaited_once()
        assert cog.engine.queue_snapshot(1) == (None, ())
        assert not cog.engine.is_connected(1)
    finally:
        await cog.engine.disconnect_and_cleanup(1)
        cog.cog_unload()


@pytest.mark.asyncio
async def test_play_requires_the_requester_to_be_in_voice(monkeypatch):
    cog = music.MusicCog(SimpleNamespace(add_listener=Mock()))
    lookup = AsyncMock()
    monkeypatch.setattr(cog, "resolve_source", lookup)
    interaction = SimpleNamespace(
        guild_id=1,
        user=Mock(spec=Member, voice=None),
        response=SimpleNamespace(send_message=AsyncMock()),
    )

    await cog.play.callback(cog, interaction, "A song")

    lookup.assert_not_awaited()
    response = interaction.response.send_message.call_args
    assert "voice channel" in response.args[0]
    assert response.kwargs["ephemeral"]


@pytest.mark.asyncio
@pytest.mark.parametrize("command", ["play", "radio"])
@pytest.mark.parametrize("conflict", ["channel", "capacity"])
async def test_playback_conflict_skips_source_resolution(command, conflict):
    from extensions.audio.radio import RadioCog

    bot = SimpleNamespace(add_listener=Mock())
    cog = music.MusicCog(bot) if command == "play" else RadioCog(bot)
    voice = Mock(spec=VoiceClient)
    voice.is_connected.return_value = True
    channel = SimpleNamespace()
    voice.channel = channel if conflict == "capacity" else SimpleNamespace(name="other")
    session = _audio_engine.PlaybackSession(voice)
    cog.engine.sessions[1] = session
    if conflict == "capacity":
        session.queue.extend(
            _audio_engine.QueueItem("https://example.test/track", "Track", "1:00")
            for _ in range(50)
        )
    interaction = SimpleNamespace(
        guild_id=1,
        user=Mock(spec=Member, voice=SimpleNamespace(channel=channel)),
        channel=SimpleNamespace(send=AsyncMock()),
        response=SimpleNamespace(defer=AsyncMock(), send_message=AsyncMock()),
        followup=SimpleNamespace(send=AsyncMock()),
    )
    if command == "play":
        cog.resolve_source = AsyncMock()
        await cog.play.callback(cog, interaction, "A song")
        cog.resolve_source.assert_not_awaited()
    else:
        cog.resolve_radio_station = AsyncMock()
        cog.resolve_radio_stream_url = AsyncMock()
        await cog.play_resolved_radio_station(interaction, "Station")
        cog.resolve_radio_station.assert_not_awaited()
        cog.resolve_radio_stream_url.assert_not_awaited()

    interaction.response.defer.assert_not_awaited()
    response = interaction.response.send_message.await_args
    assert response.kwargs["ephemeral"]
    assert ("Queue is full" if conflict == "capacity" else "another voice channel") in (
        response.args[0]
    )


@pytest.mark.asyncio
@pytest.mark.parametrize("outcome", ["left channel", "empty playlist", "reconnected"])
async def test_play_rechecks_voice_session_after_lookup(outcome):
    cog = music.MusicCog(SimpleNamespace(add_listener=Mock()))
    voice = Mock(spec=VoiceClient)
    channel = SimpleNamespace(connect=AsyncMock(return_value=voice))
    voice.channel = channel
    voice.is_connected.return_value = True
    replacement = Mock(spec=VoiceClient, channel=channel)
    replacement.is_connected.return_value = True
    if outcome == "reconnected":
        cog.engine.sessions[1] = _audio_engine.PlaybackSession(voice)
    user = Mock(spec=Member, voice=SimpleNamespace(channel=channel))
    interaction = SimpleNamespace(
        guild_id=1,
        user=user,
        channel=SimpleNamespace(send=AsyncMock()),
        response=SimpleNamespace(defer=AsyncMock()),
        followup=SimpleNamespace(send=AsyncMock()),
    )

    async def lookup(_query):
        if outcome == "left channel":
            user.voice = None
        elif outcome == "reconnected":
            await cog.engine.disconnect_and_cleanup(1)
            cog.engine.sessions[1] = _audio_engine.PlaybackSession(replacement)
            return {"title": "Track", "url": "https://example.test/stream"}
        return {"_type": "playlist", "entries": [{"title": "Unavailable"}]}

    cog.resolve_source = lookup

    await cog.play.callback(cog, interaction, "https://example.test/playlist")

    voice.play.assert_not_called()
    voice.disconnect.assert_awaited_once()
    if outcome == "reconnected":
        replacement.play.assert_not_called()
        replacement.disconnect.assert_not_awaited()
        assert cog.engine.sessions[1].voice_client is replacement
        assert not cog.engine.sessions[1].queue
    else:
        assert not cog.engine.sessions
    assert {
        "left channel": "changed voice channels",
        "empty playlist": "no playable tracks",
        "reconnected": "voice session ended",
    }[outcome] in interaction.followup.send.await_args.args[0]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("first_playable", "second_playable"), [(False, True), (False, False), (True, True)]
)
async def test_overlapping_play_requests_share_connection_until_both_finish(
    monkeypatch, first_playable, second_playable
):
    cog = music.MusicCog(SimpleNamespace(add_listener=Mock()))
    voice = Mock(spec=VoiceClient)
    voice.channel = SimpleNamespace(connect=AsyncMock(return_value=voice))
    voice.is_connected.return_value = True
    voice.is_playing.return_value = False
    voice.is_paused.return_value = False
    monkeypatch.setattr(_audio_engine, "FFmpegOpusAudio", Mock())
    first_query = "First track" if first_playable else "https://example.test/playlist"
    opened = asyncio.Event()
    loading_second = asyncio.Event()
    finish_first = asyncio.Event()
    finish_second = asyncio.Event()
    connect = voice.channel.connect

    async def open_voice(**_kwargs):
        opened.set()
        return voice

    connect.side_effect = open_voice

    async def lookup(query):
        if query == first_query:
            await finish_first.wait()
            if not first_playable:
                return {"_type": "playlist", "entries": [{"title": "Unavailable"}]}
        else:
            loading_second.set()
            await finish_second.wait()
            if not second_playable:
                raise ValueError("No results found")
        return {"title": query, "url": "https://example.test/stream"}

    monkeypatch.setattr(cog, "resolve_source", lookup)

    def play(query):
        interaction = SimpleNamespace(
            guild_id=1,
            user=Mock(spec=Member, voice=SimpleNamespace(channel=voice.channel)),
            channel=SimpleNamespace(send=AsyncMock()),
            response=SimpleNamespace(defer=AsyncMock()),
            followup=SimpleNamespace(send=AsyncMock()),
        )
        return asyncio.create_task(cog.play.callback(cog, interaction, query))

    requests = [play(first_query)]
    try:
        await asyncio.wait_for(opened.wait(), timeout=2)
        requests.append(play("Second track"))
        await asyncio.wait_for(loading_second.wait(), timeout=2)
        finish_first.set()
        await asyncio.wait_for(requests[0], timeout=2)
        if first_playable:
            session = cog.engine.sessions[1]
            await cog.engine.play_next(1, session, session.playback_id)

        connect.assert_awaited_once()
        voice.disconnect.assert_not_awaited()

        finish_second.set()
        await asyncio.wait_for(requests[1], timeout=2)
        if second_playable:
            assert voice.play.call_count == (2 if first_playable else 1)
            voice.disconnect.assert_not_awaited()
        else:
            voice.play.assert_not_called()
            voice.disconnect.assert_awaited_once()
            assert not cog.engine.sessions
    finally:
        finish_first.set()
        finish_second.set()
        await asyncio.gather(*requests, return_exceptions=True)
        await cog.engine.disconnect_and_cleanup(1)


@pytest.mark.asyncio
async def test_queue_buttons_update_the_same_message(monkeypatch):
    cog = music.MusicCog(SimpleNamespace(add_listener=Mock(), color=0))
    voice = Mock(spec=VoiceClient)
    voice.channel = SimpleNamespace()
    voice.is_connected.return_value = True
    voice.is_playing.return_value = True
    voice.is_paused.return_value = False

    def track(title):
        return _audio_engine.QueueItem("https://example.test/track", title, "1:00")

    session = _audio_engine.PlaybackSession(voice, current=track("Current"))
    session.queue.extend([track("First"), track("Second")])
    cog.engine.sessions[1] = session
    monkeypatch.setattr(_audio_engine, "shuffle", lambda items: items.reverse())
    interaction = SimpleNamespace(
        guild_id=1,
        user=Mock(spec=Member, voice=SimpleNamespace(channel=voice.channel)),
        response=SimpleNamespace(edit_message=AsyncMock(), send_message=AsyncMock()),
        message=SimpleNamespace(edit=AsyncMock()),
    )
    view = music.MusicControls(cog, guild_id=1)
    assert [button.label for button in view.children] == [
        "Pause / Resume",
        "Skip",
        "Shuffle",
        "Stop & disconnect",
    ]

    await view.shuffle.callback(interaction)
    args = interaction.response.edit_message.await_args.kwargs
    assert args["view"] is view
    assert args["embed"].description.index("Second") < args["embed"].description.index(
        "First"
    )

    voice.pause.side_effect = lambda: setattr(voice.is_paused, "return_value", True)
    await view.pause_or_resume.callback(interaction)
    assert (
        "Paused"
        in interaction.response.edit_message.await_args.kwargs["embed"].description
    )

    await view.skip.callback(interaction)
    voice.stop.assert_called_once()
    assert (
        "Current track skipped."
        in interaction.message.edit.await_args.kwargs["embed"].description
    )

    voice.disconnect = AsyncMock()
    await view.stop_playback.callback(interaction)
    assert all(button.disabled for button in view.children)
    assert (
        "queue is empty"
        in interaction.message.edit.await_args.kwargs["embed"].description
    )


@pytest.mark.asyncio
async def test_lookup_failure_logs_timing_without_source_url(monkeypatch, caplog):
    caplog.set_level(logging.INFO)
    cog = music.MusicCog(SimpleNamespace(add_listener=Mock()))
    lookup = Mock(side_effect=ValueError("fixture"))
    monkeypatch.setattr(cog, "search_source", lookup)
    try:
        with pytest.raises(ValueError):
            await cog.resolve_source("https://example.test/secret")
        assert "music_source_lookup outcome=failed elapsed_ms=" in caplog.text
        assert "example.test" not in caplog.text
    finally:
        cog.cog_unload()


@pytest.mark.asyncio
async def test_lookup_cancellation_is_not_logged_as_extraction_failure(
    monkeypatch, caplog
):
    caplog.set_level(logging.INFO)
    cog = music.MusicCog(SimpleNamespace(add_listener=Mock()))
    extraction = asyncio.get_running_loop().create_future()
    executor = Mock(return_value=extraction)
    monkeypatch.setattr(
        music, "get_running_loop", lambda: SimpleNamespace(run_in_executor=executor)
    )
    request = asyncio.create_task(cog.resolve_source("https://example.test/secret"))
    try:
        await asyncio.sleep(0)
        await asyncio.sleep(0)
        executor.assert_called_once()
        next(iter(cog.source_lookups.values())).cancel()
        with pytest.raises(asyncio.CancelledError):
            await request
        assert "music_source_lookup outcome=cancelled elapsed_ms=" in caplog.text
        assert "outcome=failed" not in caplog.text
        assert "example.test" not in caplog.text
        assert not cog.source_cache
    finally:
        request.cancel()
        await asyncio.gather(request, return_exceptions=True)
        cog.cog_unload()


@pytest.mark.asyncio
@pytest.mark.parametrize("unload", [False, True])
async def test_shared_lookup_keeps_one_timer_and_respects_cache_lifecycle(
    monkeypatch, caplog, unload
):
    caplog.set_level(logging.INFO)
    cog = music.MusicCog(SimpleNamespace(add_listener=Mock()))
    loop = asyncio.get_running_loop()
    extraction = loop.create_future()
    executor = Mock(return_value=extraction)
    monkeypatch.setattr(
        music,
        "get_running_loop",
        lambda: SimpleNamespace(run_in_executor=executor, call_later=loop.call_later),
    )
    monkeypatch.setattr(music, "perf_counter", Mock(side_effect=[1.0, 3.0]))
    info = {
        "title": "Fixture",
        "url": "https://example.test/stream?expire=9999999999",
        "webpage_url": "https://example.test/source",
    }
    first = asyncio.create_task(cog.resolve_source("Fixture"))
    second = asyncio.create_task(cog.resolve_source("fixture"))
    try:
        await asyncio.sleep(0)
        await asyncio.sleep(0)
        executor.assert_called_once()
        first.cancel()
        with pytest.raises(asyncio.CancelledError):
            await first
        assert not extraction.cancelled()
        if unload:
            cog.cog_unload()
        extraction.set_result(info)
        assert await second is info
        if unload:
            assert not cog.source_cache
            assert cog.cache_expiry is None
        else:
            assert await cog.resolve_source("fixture") is info
            assert await cog.resolve_source(info["webpage_url"]) is info
            assert cog.source_cache["fixture"][0] == cog.stream_valid_until(info["url"])
        assert [
            r.message for r in caplog.records if "music_source_lookup" in r.message
        ] == ["music_source_lookup outcome=ok elapsed_ms=2000"]
        assert "example.test" not in caplog.text
    finally:
        first.cancel()
        second.cancel()
        await asyncio.gather(first, second, return_exceptions=True)
        cog.cog_unload()


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "interruption", ["stop", "reconnect", "supersede", "disconnect"]
)
async def test_interrupted_queue_refresh_emits_no_started_metric(
    monkeypatch, caplog, interruption
):
    caplog.set_level(logging.INFO)
    engine = _audio_engine.AudioEngine(SimpleNamespace(loop=asyncio.get_running_loop()))
    voice = Mock(spec=VoiceClient)
    voice.is_connected.return_value = True
    channel = SimpleNamespace(send=AsyncMock())
    engine.sessions[1] = _audio_engine.PlaybackSession(voice, command_channel=channel)
    extraction = asyncio.get_running_loop().create_future()

    async def refresh(_source):
        return await extraction

    source = Mock()
    monkeypatch.setattr(_audio_engine, "FFmpegOpusAudio", source)
    item = _audio_engine.QueueItem(
        "https://example.test/source", "Fixture", "1:00", refresh_stream=refresh
    )
    transition = asyncio.create_task(engine.play_next_track_and_announce(1, item))
    try:
        await asyncio.sleep(0)
        if interruption == "stop":
            await engine.disconnect_and_cleanup(1)
        elif interruption == "reconnect":
            engine.sessions[1] = _audio_engine.PlaybackSession(Mock(spec=VoiceClient))
        elif interruption == "supersede":
            assert await engine.play_song(
                1,
                _audio_engine.QueueItem(
                    "source", "New", "1:00", stream_url="https://example.test/new"
                ),
            )
        else:
            voice.is_connected.return_value = False
        extraction.set_result(("https://example.test/stream", True))
        await transition
        assert source.call_count == (1 if interruption == "supersede" else 0)
        channel.send.assert_not_awaited()
        assert "queue_transition_started" not in caplog.text
    finally:
        transition.cancel()
        await asyncio.gather(transition, return_exceptions=True)
        await engine.disconnect_and_cleanup(1)


@pytest.mark.asyncio
async def test_concurrent_queue_transitions_have_independent_timers(
    monkeypatch, caplog
):
    caplog.set_level(logging.INFO)
    engine = _audio_engine.AudioEngine(SimpleNamespace(loop=asyncio.get_running_loop()))
    pending = {
        str(guild): asyncio.get_running_loop().create_future() for guild in (1, 2)
    }

    async def refresh(source):
        return await pending[source]

    monkeypatch.setattr(_audio_engine, "FFmpegOpusAudio", Mock())
    monkeypatch.setattr(
        _audio_engine, "perf_counter", Mock(side_effect=[1.0, 2.0, 4.0, 7.0])
    )
    transitions = []
    for guild in (1, 2):
        voice = Mock(spec=VoiceClient)
        voice.is_connected.return_value = True
        engine.sessions[guild] = _audio_engine.PlaybackSession(voice)
        item = _audio_engine.QueueItem(
            str(guild), "Fixture", "1:00", refresh_stream=refresh
        )
        transitions.append(
            asyncio.create_task(engine.play_next_track_and_announce(guild, item))
        )
    try:
        await asyncio.sleep(0)
        for guild, transition in zip((1, 2), transitions, strict=True):
            pending[str(guild)].set_result(("https://example.test/stream", True))
            await transition
            engine.sessions[guild].voice_client.play.assert_called_once()
        assert [
            r.message for r in caplog.records if "queue_transition_started" in r.message
        ] == [
            "queue_transition_started guild=1 elapsed_ms=3000",
            "queue_transition_started guild=2 elapsed_ms=5000",
        ]
    finally:
        for transition in transitions:
            transition.cancel()
        await asyncio.gather(*transitions, return_exceptions=True)
        for guild in (1, 2):
            await engine.disconnect_and_cleanup(guild)
