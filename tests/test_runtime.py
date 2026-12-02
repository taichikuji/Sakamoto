from importlib import import_module
from types import SimpleNamespace
from unittest.mock import Mock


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
