from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest
from discord import HTTPException, Permissions, app_commands

from extensions.community.lobby import LobbyCog
from extensions.moderation.clear import ClearCog


@pytest.mark.asyncio
async def test_clear_requires_bot_message_permissions():
    interaction = SimpleNamespace(
        permissions=Permissions.all(),
        app_permissions=Permissions(view_channel=True, read_message_history=True),
    )
    with pytest.raises(app_commands.BotMissingPermissions) as exc_info:
        await ClearCog.clear._check_can_run(interaction)
    assert exc_info.value.missing_permissions == ["manage_messages"]


@pytest.mark.asyncio
async def test_clear_failed_delete_finishes_deferred_reply():
    error = app_commands.CommandInvokeError(
        ClearCog.clear, HTTPException(SimpleNamespace(status=500, reason="Error"), "")
    )
    interaction = SimpleNamespace(
        response=SimpleNamespace(is_done=lambda: True, send_message=AsyncMock()),
        followup=SimpleNamespace(send=AsyncMock()),
    )
    await ClearCog.clear_error(ClearCog(Mock()), interaction, error)

    interaction.response.send_message.assert_not_awaited()
    interaction.followup.send.assert_awaited_once()
    assert "Some may already be deleted" in interaction.followup.send.call_args.args[0]
    assert interaction.followup.send.call_args.kwargs["ephemeral"] is True


@pytest.mark.asyncio
@pytest.mark.parametrize("move_fails", [False, True])
async def test_lobby_cleanup_only_when_member_could_not_move(tmp_path, move_fails):
    error = HTTPException(SimpleNamespace(status=500, reason="Error"), "")
    channel = SimpleNamespace(
        id=20, delete=AsyncMock(), send=AsyncMock(side_effect=error)
    )
    guild = SimpleNamespace(create_voice_channel=AsyncMock(return_value=channel))
    member = Mock(guild=guild, display_name="Lobby Owner", mention="<@2>")
    member.move_to = AsyncMock(side_effect=error if move_fails else None)
    generator = SimpleNamespace(category=None, overwrites={})
    bot = SimpleNamespace(db_path=str(tmp_path / "sakamoto.sqlite"), color=0)
    cog = LobbyCog(bot)
    await cog.cog_load()

    await cog._create_lobby(member, generator)

    member.move_to.assert_awaited_once_with(channel)
    if move_fails:
        channel.delete.assert_awaited_once()
        channel.send.assert_not_awaited()
    else:
        channel.delete.assert_not_awaited()
        channel.send.assert_awaited_once()
    assert not cog.control_views
    restarted = LobbyCog(bot)
    await restarted.cog_load()
    assert restarted.active_channels == (set() if move_fails else {channel.id})
