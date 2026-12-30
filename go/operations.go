package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type applicationAPI interface {
	GetCurrentApplication(...rest.RequestOpt) (*discord.Application, error)
}
type applicationOwners struct {
	mu  sync.Mutex
	ids map[snowflake.ID]bool
}

func ownerIDs(app *discord.Application) map[snowflake.ID]bool {
	ids := make(map[snowflake.ID]bool)
	if app == nil {
		return ids
	}
	if app.Team != nil {
		for _, member := range app.Team.Members {
			if member.Role == discord.TeamRoleAdmin || member.Role == discord.TeamRoleDeveloper {
				ids[member.User.ID] = true
			}
		}
	} else if app.Owner != nil {
		ids[app.Owner.ID] = true
	}
	return ids
}

func (o *applicationOwners) allowed(ctx context.Context, api applicationAPI, user snowflake.ID) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ids == nil {
		app, err := api.GetCurrentApplication(rest.WithCtx(ctx))
		if err != nil {
			return false, err
		}
		o.ids = ownerIDs(app)
	}
	return user != 0 && o.ids[user], nil
}

func operationCommands() []discord.SlashCommandCreate {
	return []discord.SlashCommandCreate{
		{Name: "shutdown", Description: "Shuts down the bot gracefully."},
		{Name: "sync", Description: "Sync application commands to the test guild (Bot Owner Only)."},
	}
}

type guildCommandAPI interface {
	GetGlobalCommands(snowflake.ID, bool, ...rest.RequestOpt) ([]discord.ApplicationCommand, error)
	SetGlobalCommands(snowflake.ID, []discord.ApplicationCommandCreate, ...rest.RequestOpt) ([]discord.ApplicationCommand, error)
	SetGuildCommands(snowflake.ID, snowflake.ID, []discord.ApplicationCommandCreate, ...rest.RequestOpt) ([]discord.ApplicationCommand, error)
}

// Only this confirmed development app/guild may remove inherited globals.
// This is migration cleanup, not a production command registration policy.
const (
	developmentApplication snowflake.ID = 724297357675462758
	developmentGuild       snowflake.ID = 1356701592157556987
)

func replaceTestGuildCommands(ctx context.Context, api guildCommandAPI, application, guild snowflake.ID, commands []discord.SlashCommandCreate) ([]discord.ApplicationCommand, error) {
	if application == 0 || guild == 0 {
		return nil, fmt.Errorf("test application and guild are required")
	}
	if application == developmentApplication && guild == developmentGuild {
		legacy, err := api.GetGlobalCommands(application, false, rest.WithCtx(ctx))
		if err != nil {
			return nil, fmt.Errorf("inspect legacy development commands: %w", err)
		}
		if len(legacy) != 0 {
			remaining, err := api.SetGlobalCommands(application, []discord.ApplicationCommandCreate{}, rest.WithCtx(ctx))
			if err != nil {
				return nil, fmt.Errorf("remove legacy development commands: %w", err)
			}
			if len(remaining) != 0 {
				return nil, fmt.Errorf("legacy development global commands remain")
			}
		}
	}
	creates := make([]discord.ApplicationCommandCreate, len(commands))
	for i, command := range commands {
		// Python applies its guild-only context at command tree serialization.
		command.Contexts = []discord.InteractionContextType{discord.InteractionContextTypeGuild}
		creates[i] = command
	}
	return api.SetGuildCommands(application, guild, creates, rest.WithCtx(ctx))
}
func syncTestGuild(ctx context.Context, api guildCommandAPI, application, guild snowflake.ID, commands []discord.SlashCommandCreate) (string, error) {
	synced, err := replaceTestGuildCommands(ctx, api, application, guild, commands)
	if err != nil {
		return "", err
	}
	message := fmt.Sprintf("Synced %d commands guild %s.", len(synced), guild)
	if len(synced) == 0 {
		message = fmt.Sprintf("No commands synced guild %s.", guild)
	}
	return message + "\n\n**Note:** Restart Discord client to see changes.", nil
}

func configureOperations(action string, ctx context.Context, shutdown context.CancelFunc, guild func() snowflake.ID, commands func() []discord.SlashCommandCreate, owners *applicationOwners) listener {
	return listen(func(e *events.ApplicationCommandInteractionCreate) {
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if !ok || data.CommandName() != action || ctx.Err() != nil || e.GuildID() == nil || *e.GuildID() != guild() {
			return
		}
		go func() {
			outcome := trackCommand(e)
			defer outcome.finish(false)
			work, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if e.DeferCreateMessage(true, rest.WithCtx(work)) != nil {
				return
			}
			allowed, err := owners.allowed(work, e.Client().Rest, e.User().ID)
			message := ":x: Only the bot owner can run this command."
			if err != nil {
				message = ":x: Could not verify the bot owner. Try again later."
			} else if allowed {
				if data.CommandName() == "sync" {
					message, err = syncTestGuild(work, e.Client().Rest, e.ApplicationID(), guild(), commands())
					if err != nil {
						message = "Failed to sync the test guild. Try again later."
					}
				} else {
					name := "Sakamoto-Go"
					if user, ok := e.Client().Caches.SelfUser(); ok {
						name = user.Username
					}
					message = ":wave: Shutting down " + name + "..."
				}
			}
			_, replyErr := e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(work))
			outcome.finish(replyErr == nil && err == nil && allowed)
			if replyErr == nil && err == nil && allowed && data.CommandName() == "shutdown" {
				shutdown()
			}
		}()
	})
}
