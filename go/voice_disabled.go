//go:build !voicesmoke

package main

import (
	"context"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/snowflake/v2"
)

func configureVoice(context.Context, func() snowflake.ID, *loader) ([]bot.ConfigOpt, func()) {
	return nil, func() {}
}
