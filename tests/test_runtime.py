import json
import os
import subprocess
import sys
import time
from importlib import import_module
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest


def test_new_messages_are_dispatched_without_being_cached(monkeypatch):
    monkeypatch.setenv("TOKEN", "unit-test-token")
    bot = import_module("main").Sakamoto()
    state = bot._connection
    guild = SimpleNamespace(get_member=lambda _: None)
    channel = SimpleNamespace(guild=guild)
    monkeypatch.setattr(
        state, "_get_guild_channel", Mock(return_value=(channel, guild))
    )
    dispatch = Mock()
    monkeypatch.setattr(state, "dispatch", dispatch)

    state.parse_message_create(
        {
            "id": "111111111111111111",
            "channel_id": "222222222222222222",
            "type": 0,
            "content": "Just testing",
            "author": {
                "id": "333333333333333333",
                "username": "fixture",
                "avatar": None,
                "discriminator": "0",
            },
        }
    )

    (event, message), _ = dispatch.call_args
    assert event == "message"
    assert message.content == "Just testing"
    assert not bot.cached_messages


@pytest.mark.asyncio
async def test_gateway_healthcheck_tracks_readiness_reconnect_and_stalls(
    monkeypatch, tmp_path
):
    monkeypatch.setenv("TOKEN", "unit-test-token")
    health_file = tmp_path / "health"
    monkeypatch.setenv("SAKAMOTO_HEALTH_FILE", str(health_file))
    bot = import_module("main").Sakamoto()
    command = next(
        line.removeprefix("  CMD ")
        for line in Path("Dockerfile").read_text().splitlines()
        if line.startswith('  CMD ["python", "-c"')
    )
    _, *args = json.loads(command)

    def healthy():
        return subprocess.run([sys.executable, *args], check=False).returncode == 0

    monkeypatch.setattr(bot, "is_ready", Mock(return_value=True))
    monkeypatch.setattr(bot, "change_presence", AsyncMock())
    bot._connection.user = SimpleNamespace(name="Fixture", id=1)
    assert not healthy()
    async with bot:
        await bot.on_ready()
        assert healthy()
        await bot.on_disconnect()
        assert not healthy()
        await bot._health_heartbeat()
        assert not healthy()
        await bot.on_resumed()
        assert healthy()
        expired = time.time() - 60
        os.utime(health_file, (expired, expired))
        assert not healthy()
        await bot._health_heartbeat()
        assert healthy()
        bot.is_ready.return_value = False
        await bot._health_heartbeat()
        assert not healthy()
        bot.is_ready.return_value = True
        await bot.on_resumed()
        assert healthy()
    assert not healthy()
