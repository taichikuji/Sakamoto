package main

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func mentionSync(content string, botID snowflake.ID) bool {
	if botID == 0 {
		return false
	}
	for _, prefix := range []string{"<@" + botID.String() + "> ", "<@!" + botID.String() + "> "} {
		if !strings.HasPrefix(content, prefix) {
			continue
		}
		word := strings.TrimPrefix(content, prefix)
		if end := strings.IndexFunc(word, unicode.IsSpace); end >= 0 {
			word = word[:end]
		}
		return strings.EqualFold(word, "sync")
	}
	return false
}
func configurePrefixSync(ctx context.Context, guild func() snowflake.ID, commands func() []discord.SlashCommandCreate, owners *applicationOwners) []bot.ConfigOpt {
	return []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuildMessages, gateway.IntentMessageContent)),
		bot.WithEventListenerFunc(func(e *events.MessageCreate) {
			if ctx.Err() != nil || e.GuildID == nil || *e.GuildID != guild() || e.Message.Author.Bot || !mentionSync(e.Message.Content, e.Client().ID()) {
				return
			}
			go func() {
				if err := replyPrefixSync(ctx, e, guild(), commands(), owners); err != nil && ctx.Err() == nil {
					slog.Warn("Could not reply to owner mention sync")
				}
			}()
		}),
	}
}
func replyPrefixSync(ctx context.Context, e *events.MessageCreate, guild snowflake.ID, commands []discord.SlashCommandCreate, owners *applicationOwners) error {
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	allowed, err := owners.allowed(work, e.Client().Rest, e.Message.Author.ID)
	message := ":x: Only the bot owner can run this command."
	if err != nil {
		message = ":x: Could not verify the bot owner. Try again later."
	} else if allowed {
		message, err = syncTestGuild(work, e.Client().Rest, e.Client().ApplicationID, guild, commands)
		if err != nil {
			message = "Failed to sync the test guild. Try again later."
		}
	}
	_, err = e.Client().Rest.CreateMessage(e.ChannelID, discord.MessageCreate{Content: message, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(work))
	return err
}
