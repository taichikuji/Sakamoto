package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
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
	if len(os.Args) == 2 && os.Args[1] == "--token-file" {
		secret, err := os.ReadFile("/run/secrets/dev_token")
		if err != nil {
			slog.Error("Set TOKEN in the repository .env to your separate dev bot token")
			os.Exit(1)
		}
		token = string(secret)
	}
	if err := run(ctx, token, os.Getenv("SAKAMOTO_GO_GUILD_ID")); err != nil {
		if ctx.Err() != nil {
			slog.Info("Sakamoto-Go stopped")
			return
		}
		slog.Error("Sakamoto-Go stopped", "error", err)
		os.Exit(1)
	}
	slog.Info("Sakamoto-Go stopped")
}

func run(ctx context.Context, token, guild string) error {
	startedAt := time.Now()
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

	commands := []discord.SlashCommandCreate{
		{Name: commandName, Description: "Check that the experimental Go bot is online."},
		{Name: "info", Description: "Learn about Sakamoto and check its uptime."},
	}
	readyGuilds := make(chan []discord.UnavailableGuild, 1)
	var selected atomic.Uint64
	testGuild := func() snowflake.ID { return snowflake.ID(selected.Load()) }
	voiceCommands, voiceOpts, waitForVoice := configureVoice(ctx, testGuild)
	opts := []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuilds)),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagGuilds)),
		bot.WithEventListenerFunc(func(event *events.Ready) {
			select {
			case readyGuilds <- event.Guilds:
			default:
			}
		}),
		bot.WithEventListenerFunc(func(event *events.ApplicationCommandInteractionCreate) {
			if err := reply(event, testGuild(), startedAt); err != nil {
				slog.Warn("could not reply to Sakamoto-Go command")
			}
		}),
	}
	commands = append(commands, voiceCommands...)
	opts = append(opts, voiceOpts...)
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

func reply(event *events.ApplicationCommandInteractionCreate, guildID snowflake.ID, startedAt time.Time) error {
	data, ok := event.Data.(discord.SlashCommandInteractionData)
	if id := event.GuildID(); guildID == 0 || id == nil || *id != guildID || !ok {
		return nil
	}
	switch data.CommandName() {
	case commandName:
		err := event.CreateMessage(discord.MessageCreate{
			Content: "Sakamoto-Go is online.",
			Flags:   discord.MessageFlagEphemeral,
		})
		if err == nil {
			slog.Info("Replied to Sakamoto-Go test command", "guild_id", guildID)
		}
		return err
	case "info":
		return event.CreateMessage(discord.MessageCreate{
			Embeds: []discord.Embed{infoEmbed(time.Since(startedAt), event.Client().Caches.GuildsLen())},
		})
	default:
		return nil
	}
}

func infoEmbed(uptime time.Duration, servers int) discord.Embed {
	inline := true
	return discord.Embed{
		Title: "Sakamoto-Go",
		Color: 0xFF3351,
		Fields: []discord.EmbedField{
			{Name: "Uptime", Value: fmt.Sprintf("%dh %dm", uptime/time.Hour, uptime/time.Minute%60), Inline: &inline},
			{Name: "Servers", Value: fmt.Sprint(servers), Inline: &inline},
			{Name: "Runtime", Value: "Go " + strings.TrimPrefix(runtime.Version(), "go"), Inline: &inline},
			{Name: "OS", Value: runtime.GOOS + " · " + runtime.GOARCH, Inline: &inline},
			{Name: "Project", Value: "[GitHub](https://github.com/taichikuji/Sakamoto)", Inline: &inline},
		},
	}
}
