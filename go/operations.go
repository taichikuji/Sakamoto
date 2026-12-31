package main

import (
	"context"
	"errors"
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
	description := "Sync application commands to the test guild (Bot Owner Only)."
	if production {
		description = "Sync application commands globally and to current guild (Bot Owner Only)."
	}
	return []discord.SlashCommandCreate{
		{Name: "shutdown", Description: "Shuts down the bot gracefully."},
		{Name: "sync", Description: description},
	}
}

type guildCommandAPI interface {
	SetGlobalCommands(snowflake.ID, []discord.ApplicationCommandCreate, ...rest.RequestOpt) ([]discord.ApplicationCommand, error)
	SetGuildCommands(snowflake.ID, snowflake.ID, []discord.ApplicationCommandCreate, ...rest.RequestOpt) ([]discord.ApplicationCommand, error)
}

func registerCommands(ctx context.Context, api guildCommandAPI, application, guild snowflake.ID, commands []discord.SlashCommandCreate) ([]discord.ApplicationCommand, error) {
	if application == 0 || !production && guild == 0 || production && (guild != 0 || len(commands) == 0) {
		return nil, fmt.Errorf("invalid command scope")
	}
	creates := make([]discord.ApplicationCommandCreate, len(commands))
	for i, command := range commands {
		// Python applies its guild-only context at command tree serialization.
		command.Contexts = []discord.InteractionContextType{discord.InteractionContextTypeGuild}
		creates[i] = command
	}
	if production {
		return api.SetGlobalCommands(application, creates, rest.WithCtx(ctx))
	}
	return api.SetGuildCommands(application, guild, creates, rest.WithCtx(ctx))
}

func syncCommands(ctx context.Context, api guildCommandAPI, application, guild snowflake.ID, commands []discord.SlashCommandCreate) (string, error) {
	if guild == 0 || application == 0 {
		return "", fmt.Errorf("missing application or guild")
	}
	describe := func(scope string, n int, err error) string {
		if err != nil {
			return "Failed sync " + scope + ". Try again later."
		}
		if n == 0 {
			return "No commands synced " + scope + "."
		}
		return fmt.Sprintf("Synced %d commands %s.", n, scope)
	}
	var message string
	var globalErr error
	var synced []discord.ApplicationCommand
	var err error
	if production {
		globals, globalErrResult := registerCommands(ctx, api, application, 0, commands)
		globalErr = globalErrResult
		message = describe("globally", len(globals), globalErr) + "\n"
		// Python has no guild-specific commands. Do not duplicate global commands.
		synced, err = api.SetGuildCommands(application, guild, []discord.ApplicationCommandCreate{}, rest.WithCtx(ctx))
	} else {
		synced, err = registerCommands(ctx, api, application, guild, commands)
	}
	return message + describe("guild "+guild.String(), len(synced), err) + "\n\n**Note:** Restart Discord client to see changes.", errors.Join(globalErr, err)
}

func configureOperations(action string, ctx context.Context, shutdown context.CancelFunc, guild func() snowflake.ID, commands func() []discord.SlashCommandCreate, owners *applicationOwners) listener {
	return listen(func(e *events.ApplicationCommandInteractionCreate) {
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if !ok || data.CommandName() != action || ctx.Err() != nil || e.GuildID() == nil || !allowsGuild(guild(), *e.GuildID()) {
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
					message, err = syncCommands(work, e.Client().Rest, e.ApplicationID(), *e.GuildID(), commands())

				} else {
					name := "Sakamoto"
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
