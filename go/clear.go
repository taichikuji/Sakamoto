package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
)

// Selected-guild registration alone never authorizes destructive moderation.
func moderationEnabled(guild snowflake.ID) bool {
	return production || guild != 0 && os.Getenv("SAKAMOTO_GO_MODERATION_GUILD_ID") == guild.String()
}

func clearCommand() discord.SlashCommandCreate {
	permissions := discord.PermissionManageMessages
	minimum, maximum := 1, 100
	return discord.SlashCommandCreate{Name: "clear", Description: "Remove messages in bulk. Defaults to 1 message.", DefaultMemberPermissions: omit.New(&permissions), Options: []discord.ApplicationCommandOption{
		discord.ApplicationCommandOptionInt{Name: "amount", Description: "Number of messages to remove (1–100). Defaults to 1.", MinValue: &minimum, MaxValue: &maximum},
		discord.ApplicationCommandOptionUser{Name: "user", Description: "Only remove messages authored by this member."},
	}}
}

// This side-effect boundary is also used by simulations: tests never delete real messages.
type clearAPI interface {
	GetMessages(snowflake.ID, snowflake.ID, snowflake.ID, snowflake.ID, int, ...rest.RequestOpt) ([]discord.Message, error)
	DeleteMessage(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error
	BulkDeleteMessages(snowflake.ID, []snowflake.ID, ...rest.RequestOpt) error
}

func hasPermission(actual, need discord.Permissions) bool {
	return actual.Has(discord.PermissionAdministrator) || actual.Has(need)
}

func clearPermissionError(caller, botPermissions discord.Permissions) string {
	var missing []string
	for _, p := range []struct {
		permission discord.Permissions
		name       string
	}{{discord.PermissionViewChannel, "View Channel"}, {discord.PermissionReadMessageHistory, "Read Message History"}, {discord.PermissionManageMessages, "Manage Messages"}} {
		if !hasPermission(botPermissions, p.permission) {
			missing = append(missing, p.name)
		}
	}
	if len(missing) > 0 {
		return "Sakamoto needs these permissions here: " + strings.Join(missing, ", ") + "."
	}
	if !hasPermission(caller, discord.PermissionManageMessages) {
		return "You need Manage Messages to use this command."
	}
	return ""
}

func clearMessages(ctx context.Context, api clearAPI, channel snowflake.ID, amount int, user snowflake.ID, now time.Time) (int, error) {
	if amount < 1 || amount > 100 {
		return 0, errors.New("amount must be between 1 and 100")
	}
	var selected []discord.Message
	var before snowflake.ID
	for len(selected) < amount {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		limit := 100
		if user == 0 {
			limit = amount
		}
		messages, err := api.GetMessages(channel, 0, before, 0, limit, rest.WithCtx(ctx))
		if err != nil {
			return 0, err
		}
		if len(messages) == 0 {
			break
		}
		for _, message := range messages {
			if message.Type.Deleteable() && (user == 0 || message.Author.ID == user) {
				selected = append(selected, message)
				if len(selected) == amount {
					break
				}
			}
		}
		last := messages[len(messages)-1].ID
		if user == 0 || last == before || len(messages) < limit {
			break
		}
		before = last
	}
	var recent, old []snowflake.ID
	for _, message := range selected {
		if message.ID.Time().Before(now.Add(-14 * 24 * time.Hour)) {
			old = append(old, message.ID)
		} else {
			recent = append(recent, message.ID)
		}
	}
	deleted := 0
	if len(recent) == 1 {
		if err := api.DeleteMessage(channel, recent[0], rest.WithCtx(ctx)); err != nil {
			return deleted, err
		}
		deleted++
	} else if len(recent) > 1 {
		if err := api.BulkDeleteMessages(channel, recent, rest.WithCtx(ctx)); err != nil {
			return deleted, err
		}
		deleted += len(recent)
	}
	for _, id := range old {
		if err := api.DeleteMessage(channel, id, rest.WithCtx(ctx)); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

func configureClear(ctx context.Context, guild func() snowflake.ID) listener {
	return listen(func(e *events.ApplicationCommandInteractionCreate) {
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if !ok || data.CommandName() != "clear" || e.GuildID() == nil || !allowsGuild(guild(), *e.GuildID()) || ctx.Err() != nil {
			return
		}
		handleClear(ctx, e, data)
	})
}

func handleClear(ctx context.Context, e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData) {
	outcome := trackCommand(e)
	reply := func(text string) {
		outcome.finish(false)
		_ = e.CreateMessage(discord.MessageCreate{Content: text, Flags: discord.MessageFlagEphemeral, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}})
	}
	member := e.Member()
	if e.GuildID() == nil || member == nil {
		reply(":x: This command can only be used in a server.")
		return
	}
	botPermissions := discord.Permissions(0)
	if p := e.AppPermissions(); p != nil {
		botPermissions = *p
	}
	if text := clearPermissionError(member.Permissions, botPermissions); text != "" {
		reply(text)
		return
	}
	if !moderationEnabled(*e.GuildID()) {
		reply("Message deletion is disabled in this development server.")
		return
	}
	amount, present := data.OptInt("amount")
	if !present {
		amount = 1
	}
	if amount < 1 || amount > 100 {
		reply(":x: Amount must be between 1 and 100.")
		return
	}
	go func() {
		defer outcome.finish(false)
		work, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		if e.DeferCreateMessage(true, rest.WithCtx(work)) != nil {
			return
		}
		switch e.Channel().Type() {
		case discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews, discord.ChannelTypeGuildPublicThread, discord.ChannelTypeGuildPrivateThread, discord.ChannelTypeGuildNewsThread:
		default:
			message := ":x: This command can only be used in text channels."
			_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message}, rest.WithCtx(work))
			return
		}
		user, _ := data.OptSnowflake("user")
		name := ""
		if user != 0 {
			member, present := data.OptMember("user")
			if !present {
				message := "Could not finish clearing messages. Some may already be deleted."
				_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message}, rest.WithCtx(work))
				return
			}
			member.User = data.User("user")
			name = member.EffectiveName()
		}
		count, err := clearMessages(work, e.Client().Rest, e.Channel().ID(), amount, user, time.Now())
		message := fmt.Sprintf(":wastebasket: Deleted %d messages.", count)
		if user != 0 {
			message = fmt.Sprintf(":wastebasket: Deleted %d messages from %s.", count, name)
		}
		if err != nil {
			message = "Could not finish clearing messages. Some may already be deleted."
		}
		update, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		_, replyErr := e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(update))
		outcome.finish(err == nil && replyErr == nil)
	}()
}
