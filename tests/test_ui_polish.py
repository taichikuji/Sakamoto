from time import monotonic
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest
from discord import Colour, Member, app_commands

from extensions.general.help import HelpCog
from extensions.general.info import InfoCog
from extensions.moderation.votekick import ModerationCog, VotekickView


@pytest.mark.asyncio
async def test_help_overview_omits_only_duplicate_usage():
    @app_commands.command(name="queue", description="Show the queue.")
    async def queue(interaction):
        pass

    @app_commands.command(name="play", description="Play a track.")
    async def play(interaction, query: str):
        pass

    tree = SimpleNamespace(
        get_commands=lambda: [queue, play],
        get_command={"queue": queue, "play": play}.get,
    )
    cog = HelpCog(SimpleNamespace(tree=tree, color=0xFF3351))
    send = AsyncMock()
    interaction = SimpleNamespace(response=SimpleNamespace(send_message=send))
    await cog.show_help.callback(cog, interaction)
    overview = send.await_args.kwargs["embed"]
    assert overview.fields[0].value == "Show the queue."
    assert "`/play <query>`" in overview.fields[1].value

    await cog.show_help.callback(cog, interaction, "queue")
    detail = send.await_args.kwargs["embed"]
    assert detail.fields[0].value == "`/queue`"


def test_info_preserves_details_without_intro_copy():
    bot = SimpleNamespace(color=0xFF3351, guilds=[object()], started_at=monotonic())
    embed = InfoCog(bot).create_embed()
    assert embed.title == "Sakamoto"
    assert not embed.description
    assert embed.color.value == bot.color
    assert [field.name for field in embed.fields] == [
        "Uptime",
        "Servers",
        "Runtime",
        "OS",
        "Project",
    ]


@pytest.mark.asyncio
@pytest.mark.parametrize("outcome", ["expired", "passed", "not removed"])
async def test_votekick_terminal_embed_preserves_context(outcome, monkeypatch):
    bot = SimpleNamespace(color=0xFF3351, get_cog=Mock(return_value=None))
    cog = ModerationCog(bot)
    channel = SimpleNamespace(members=[])
    voice = SimpleNamespace(channel=channel)
    author = Mock(spec=Member, id=1, mention="<@1>", voice=voice, bot=False)
    target = Mock(
        spec=Member,
        id=2,
        mention="<@2>",
        display_name="Test member",
        voice=voice,
        bot=False,
        move_to=AsyncMock(),
    )
    channel.members.extend([author, target])
    message = SimpleNamespace(embeds=[], edit=AsyncMock())

    async def send_message(*, embed, view):
        message.embeds.append(embed)

    interaction = SimpleNamespace(
        guild=object(),
        user=author,
        original_response=AsyncMock(return_value=message),
        response=SimpleNamespace(send_message=AsyncMock(side_effect=send_message)),
    )
    monkeypatch.setattr(VotekickView, "wait", AsyncMock())
    await cog.votekick.callback(cog, interaction, target)
    view = interaction.response.send_message.await_args.kwargs["view"]
    assert message.embeds[0].footer.text == "Closes after 60 seconds of inactivity."

    if outcome == "expired":
        await view.on_timeout()
    else:
        if outcome == "not removed":
            target.voice = None
        await view.yes_button.callback(
            SimpleNamespace(
                user=author, response=SimpleNamespace(edit_message=AsyncMock())
            )
        )

    final = message.edit.await_args.kwargs["embed"]
    assert final.footer.text is None
    assert target.mention in final.description
    assert final.fields[0].value == "1"
    assert final.fields[1].value == (
        "Yes: 0 · No: 0" if outcome == "expired" else "Yes: 1 · No: 0"
    )
    assert all(button.disabled for button in view.children)
    if outcome == "expired":
        assert final.color == Colour.light_grey()
