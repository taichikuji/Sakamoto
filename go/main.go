package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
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
	ctx, shutdown := context.WithCancel(ctx)
	defer shutdown()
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
	owners := &applicationOwners{}
	db, dbErr := openMigrationDatabase("data/sakamoto-go.sqlite")
	var stats *analyticsStore
	if dbErr != nil {
		slog.Warn("Development database unavailable; persistence features disabled")
	} else {
		defer db.Close()
		stats, dbErr = newAnalytics(db)
		if dbErr != nil {
			slog.Warn("Command analytics unavailable")
		} else {
			activeAnalytics.Store(stats)
			defer func() { activeAnalytics.Store(nil); stats.close() }()
		}
	}

	commands := []discord.SlashCommandCreate{
		{Name: commandName, Description: "Check that the experimental Go bot is online."},
		infoCommand(),
	}
	readyGuilds := make(chan []discord.UnavailableGuild, 1)
	var selected atomic.Uint64
	testGuild := func() snowflake.ID { return snowflake.ID(selected.Load()) }
	voiceCommands, voiceOpts, waitForVoice := configureVoice(ctx, testGuild)
	pager := newMessagePager(ctx, testGuild)
	var client *bot.Client
	opts := []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuilds), gateway.WithPresenceOpts(gateway.WithListeningActivity("Use /help to view all commands!"), gateway.WithOnlineStatus(discord.OnlineStatusOnline))),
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
	commands = append(commands, helpCommand())
	commands = append(commands, anilistCommand())
	commands = append(commands, clearCommand())
	commands = append(commands, operationCommands()...)
	if stats != nil {
		commands = append(commands, analyticsCommand())
	}
	opts = append(opts, pager.listener())
	opts = append(opts, configureAniList(ctx, testGuild, pager)...)
	opts = append(opts, configureHelp(ctx, testGuild, func() []discord.SlashCommandCreate { return commands }, pager)...)
	opts = append(opts, voiceOpts...)
	opts = append(opts, configureClear(ctx, testGuild))
	opts = append(opts, configureOperations(ctx, shutdown, testGuild, func() []discord.SlashCommandCreate { return commands }, owners))
	opts = append(opts, configurePrefixSync(ctx, testGuild, func() []discord.SlashCommandCreate { return commands }, owners)...)
	if stats != nil {
		opts = append(opts, configureAnalytics(ctx, testGuild, func() []discord.SlashCommandCreate { return commands }, owners, stats))
	}
	opts = append(opts, configureRedirect(ctx, testGuild)...)
	steam, steamErr := newSteam(ctx, db, developmentSteamKey())
	if steamErr != nil {
		slog.Info("Steam integration unavailable", "reason", steamErr.Error())
	} else {
		commands = append(commands, steamCommand())
		opts = append(opts, configureSteam(ctx, testGuild, steam))
	}
	honey, honeyErr := newHoneypot(ctx, db)
	if honeyErr != nil {
		slog.Warn("Honeypot unavailable; core commands remain enabled")
	} else {
		commands = append(commands, honeypotCommand())
		opts = append(opts, configureHoneypot(ctx, testGuild, honey)...)
	}
	lobbies, lobbyErr := newLobbyStore(ctx, db)
	var lobbyService *lobbyRuntime
	if lobbyErr != nil {
		slog.Warn("Lobby configuration unavailable; core commands remain enabled")
	} else {
		commands = append(commands, lobbyCommand())
		opts = append(opts, configureLobbySettings(ctx, testGuild, lobbies))
		lobbyService = newLobbyRuntime(ctx, testGuild, lobbies)
		opts = append(opts, lobbyService.options()...)
	}
	var votes *votekickRuntime
	rejoin, voteErr := newRejoinBans(ctx, db)
	if voteErr != nil {
		slog.Warn("Voice Votekick unavailable; core commands remain enabled")
	} else {
		votes = newVotekickRuntime(ctx, testGuild, rejoin)
		commands = append(commands, votekickCommand())
		opts = append(opts, votes.options(func() *bot.Client { return client })...)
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
	defer func() {
		shutdown()
		waitForVoice()
		if honey != nil {
			honey.close()
		}
		if lobbyService != nil {
			lobbyService.close()
		}
		if votes != nil {
			votes.close()
		}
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
	if lobbyService != nil {
		lobbyService.reconcile(client)
	}
	if votes != nil {
		votes.resumeBans(client)
	}
	synced, err := replaceTestGuildCommands(startup, client.Rest, client.ApplicationID, guildID, commands)
	if err != nil {
		return fmt.Errorf("register test server commands: %w", err)
	}
	if len(synced) != len(commands) {
		return errors.New("Discord did not return the full test guild command catalogue")
	}
	for _, command := range commands {
		slog.Info("Registered Sakamoto-Go command", "guild_id", guildID, "command", "/"+command.Name)
	}
	slog.Info("Sakamoto-Go is ready")
	<-ctx.Done()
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
