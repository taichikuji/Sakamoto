package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

const commandName = "sakamoto-go"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Getenv("SAKAMOTO_GO_TOKEN"), os.Getenv("SAKAMOTO_GO_GUILD_ID")); err != nil {
		slog.Error("Sakamoto-Go stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, token, guild string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("set SAKAMOTO_GO_TOKEN to a separate test bot token")
	}
	guildID, err := snowflake.Parse(strings.TrimSpace(guild))
	if err != nil || guildID == 0 {
		return errors.New("set SAKAMOTO_GO_GUILD_ID to a test server ID")
	}

	client, err := disgo.New(token,
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuilds)),
		bot.WithEventListenerFunc(func(event *events.ApplicationCommandInteractionCreate) {
			if err := reply(event, guildID); err != nil {
				slog.Warn("could not reply to Sakamoto-Go command")
			}
		}),
	)
	if err != nil {
		return errors.New("could not initialize Discord client; check the test bot token")
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client.Close(closeCtx)
	}()

	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := client.OpenGateway(startup); err != nil {
		return fmt.Errorf("open Discord gateway: %w", err)
	}
	if _, err := client.Rest.CreateGuildCommand(client.ApplicationID, guildID, discord.SlashCommandCreate{
		Name:        commandName,
		Description: "Check that the experimental Go bot is online.",
	}, rest.WithCtx(startup)); err != nil {
		return fmt.Errorf("register test server command: %w", err)
	}
	slog.Info("Sakamoto-Go is ready", "guild_id", guildID, "command", "/"+commandName)
	<-ctx.Done()
	return nil
}

func reply(event *events.ApplicationCommandInteractionCreate, guildID snowflake.ID) error {
	data, ok := event.Data.(discord.SlashCommandInteractionData)
	if id := event.GuildID(); id == nil || *id != guildID || !ok || data.CommandName() != commandName {
		return nil
	}
	return event.CreateMessage(discord.MessageCreate{
		Content: "Sakamoto-Go is online.",
		Flags:   discord.MessageFlagEphemeral,
	})
}
