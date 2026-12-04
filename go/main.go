package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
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

	token := os.Getenv("SAKAMOTO_GO_TOKEN")
	if len(os.Args) == 2 && os.Args[1] == "--token-stdin" {
		var err error
		token, err = readDevToken(os.Stdin)
		if err != nil {
			slog.Error("Could not read the developer token from stdin")
			os.Exit(1)
		}
	}
	if err := run(ctx, token, os.Getenv("SAKAMOTO_GO_GUILD_ID")); err != nil {
		slog.Error("Sakamoto-Go stopped", "error", err)
		os.Exit(1)
	}
}

func readDevToken(r io.Reader) (string, error) {
	return bufio.NewReader(io.LimitReader(r, 1024)).ReadString('\n')
}

func run(ctx context.Context, token, guild string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("set SAKAMOTO_GO_TOKEN to a separate test bot token")
	}
	var configured snowflake.ID
	if guild = strings.TrimSpace(guild); guild != "" {
		id, err := snowflake.Parse(guild)
		if err != nil || id == 0 {
			return errors.New("set SAKAMOTO_GO_GUILD_ID to a valid test server ID, or leave it unset")
		}
		configured = id
	}

	commands := []discord.SlashCommandCreate{{
		Name:        commandName,
		Description: "Check that the experimental Go bot is online.",
	}}
	readyGuilds := make(chan []discord.UnavailableGuild, 1)
	var selected atomic.Uint64
	testGuild := func() snowflake.ID { return snowflake.ID(selected.Load()) }
	voiceCommand, voiceOpts, waitForVoice := configureVoice(ctx, testGuild)
	opts := []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuilds)),
		bot.WithEventListenerFunc(func(event *events.Ready) {
			select {
			case readyGuilds <- event.Guilds:
			default:
			}
		}),
		bot.WithEventListenerFunc(func(event *events.ApplicationCommandInteractionCreate) {
			if err := reply(event, testGuild()); err != nil {
				slog.Warn("could not reply to Sakamoto-Go command")
			}
		}),
	}
	if voiceCommand != nil {
		commands = append(commands, *voiceCommand)
		opts = append(opts, voiceOpts...)
	}
	client, err := disgo.New(token, opts...)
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
	var guildID snowflake.ID
	select {
	case guilds := <-readyGuilds:
		guildID, err = selectTestGuild(configured, guilds)
		if err != nil {
			return err
		}
	case <-startup.Done():
		return fmt.Errorf("wait for Discord's server list: %w", startup.Err())
	}
	selected.Store(uint64(guildID))
	for _, command := range commands {
		if _, err := client.Rest.CreateGuildCommand(client.ApplicationID, guildID, command, rest.WithCtx(startup)); err != nil {
			return fmt.Errorf("register test server command %s: %w", command.Name, err)
		}
		slog.Info("Registered Sakamoto-Go command", "guild_id", guildID, "command", "/"+command.Name)
	}
	slog.Info("Sakamoto-Go is ready")
	<-ctx.Done()
	waitForVoice()
	return nil
}

func selectTestGuild(configured snowflake.ID, guilds []discord.UnavailableGuild) (snowflake.ID, error) {
	if configured != 0 {
		for _, guild := range guilds {
			if guild.ID == configured {
				return configured, nil
			}
		}
		return 0, errors.New("the development bot is not in the configured test server")
	}
	switch len(guilds) {
	case 0:
		return 0, errors.New("invite the development bot to your test server first")
	case 1:
		if guilds[0].ID != 0 {
			return guilds[0].ID, nil
		}
		return 0, errors.New("Discord returned an invalid server ID")
	default:
		return 0, errors.New("the development bot is in multiple servers; set SAKAMOTO_GO_GUILD_ID once in your environment to select the test server")
	}
}

func reply(event *events.ApplicationCommandInteractionCreate, guildID snowflake.ID) error {
	data, ok := event.Data.(discord.SlashCommandInteractionData)
	if id := event.GuildID(); guildID == 0 || id == nil || *id != guildID || !ok || data.CommandName() != commandName {
		return nil
	}
	return event.CreateMessage(discord.MessageCreate{
		Content: "Sakamoto-Go is online.",
		Flags:   discord.MessageFlagEphemeral,
	})
}
