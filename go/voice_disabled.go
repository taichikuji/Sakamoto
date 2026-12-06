//go:build !voicesmoke

package main

import (
	"context"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func configureVoice(context.Context, func() snowflake.ID) ([]discord.SlashCommandCreate, []bot.ConfigOpt, func()) {
	return nil, nil, func() {}
}
