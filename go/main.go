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

// Set once before starting workers. Only the full runtime accepts --production.
var production bool

func runtimeToken(args []string) (string, bool, error) {
	dev := strings.TrimSpace(os.Getenv("SAKAMOTO_GO_TOKEN"))
	if len(args) == 0 || len(args) == 1 && args[0] == "--development" {
		if dev == "" && !developmentProbes {
			dev = os.Getenv("TOKEN")
		}
		return dev, false, nil
	}
	if len(args) == 1 && args[0] == "--token-file" {
		secret, err := os.ReadFile("/run/secrets/dev_token")
		return string(secret), false, err
	}
	if len(args) != 1 || args[0] != "--production" || developmentProbes {
		return "", false, errors.New("unsupported runtime mode")
	}
	for _, key := range []string{"SAKAMOTO_GO_TOKEN", "SAKAMOTO_GO_GUILD_ID", "SAKAMOTO_GO_MODERATION_GUILD_ID", "SAKAMOTO_GO_STEAM_TOKEN"} {
		if os.Getenv(key) != "" {
			return "", false, errors.New("remove development settings before --production")
		}
	}
	token := strings.TrimSpace(os.Getenv("TOKEN"))
	if token == "" {
		return "", false, errors.New("--production requires TOKEN")
	}
	return token, true, nil
}

func allowsGuild(selected, id snowflake.ID) bool {
	return id != 0 && (selected == id || production && selected == 0)
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--healthcheck" {
		if !healthy(os.Getenv("SAKAMOTO_HEALTH_FILE"), time.Now()) {
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) > 1 && os.Args[1] == "--snapshot" {
		if len(os.Args) != 4 {
			slog.Error("Usage: sakamoto-go --snapshot SOURCE DESTINATION")
			os.Exit(2)
		}
		if err := snapshotDatabase(ctx, os.Args[2], os.Args[3]); err != nil {
			slog.Error("SQLite snapshot failed", "error", err)
			os.Exit(1)
		}
		return
	}
	token, live, err := runtimeToken(os.Args[1:])
	if err != nil {
		slog.Error("Invalid configuration", "error", err)
		os.Exit(2)
	}
	production = live
	if err := run(ctx, token, os.Getenv("SAKAMOTO_GO_GUILD_ID")); err != nil {
		if ctx.Err() != nil {
			slog.Info("Sakamoto stopped")
			return
		}
		slog.Error("Sakamoto stopped", "error", err)
		os.Exit(1)
	}
	slog.Info("Sakamoto stopped")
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
	if dbErr != nil {
		if production {
			return fmt.Errorf("open database: %w", dbErr)
		}
		slog.Warn("Development database unavailable; persistence features disabled")
	} else {
		defer db.Close()
	}
	readyGuilds := make(chan []discord.UnavailableGuild, 1)
	var selected atomic.Uint64
	selectedGuild := func() snowflake.ID { return snowflake.ID(selected.Load()) }
	pager := newMessagePager(ctx, selectedGuild)
	l := &loader{ctx: ctx}
	voiceOpts, waitForVoice := configureVoice(ctx, selectedGuild, l)
	info := []discord.SlashCommandCreate{infoCommand()}
	if developmentProbes {
		info = append(info, discord.SlashCommandCreate{Name: commandName, Description: "Check that the experimental Go bot is online."})
	}
	l.add("general.info", info, func(ctx context.Context, x *extension) error {
		x.listeners = []listener{listen(func(event *events.ApplicationCommandInteractionCreate) {
			if ctx.Err() == nil && reply(event, selectedGuild(), startedAt) != nil {
				slog.Warn("could not reply to Sakamoto command")
			}
		})}
		return nil
	})
	l.add("general.help", []discord.SlashCommandCreate{helpCommand()}, func(ctx context.Context, x *extension) error {
		x.listeners = configureHelp(ctx, selectedGuild, l.commands, pager)
		return nil
	})
	l.add("integrations.anilist", []discord.SlashCommandCreate{anilistCommand()}, func(ctx context.Context, x *extension) error {
		x.listeners = configureAniList(ctx, selectedGuild, pager)
		return nil
	})
	l.add("moderation.clear", []discord.SlashCommandCreate{clearCommand()}, func(ctx context.Context, x *extension) error {
		x.listeners = []listener{configureClear(ctx, selectedGuild)}
		return nil
	})
	l.add("core.loader", loaderCommands(), func(ctx context.Context, x *extension) error {
		x.listeners = []listener{l.handler(selectedGuild, owners)}
		return nil
	})
	for _, cmd := range operationCommands() {
		l.add("core."+cmd.Name, []discord.SlashCommandCreate{cmd}, func(ctx context.Context, x *extension) error {
			x.listeners = []listener{configureOperations(cmd.Name, ctx, shutdown, selectedGuild, l.commands, owners)}
			if cmd.Name == "sync" {
				x.listeners = append(x.listeners, configurePrefixSync(ctx, selectedGuild, l.commands, owners)...)
			}
			return nil
		})
	}
	l.add("core.analytics", []discord.SlashCommandCreate{analyticsCommand()}, func(ctx context.Context, x *extension) error {
		if dbErr != nil {
			return dbErr
		}
		stats, err := newAnalytics(db)
		if err != nil {
			return err
		}
		activeAnalytics.Store(stats)
		x.close = func() { activeAnalytics.CompareAndSwap(stats, nil); stats.close() }
		x.listeners = []listener{configureAnalytics(ctx, selectedGuild, l.commands, owners, stats)}
		return nil
	})
	l.add("community.redirect", nil, func(ctx context.Context, x *extension) error {
		x.listeners = configureRedirect(ctx, selectedGuild)
		return nil
	})
	l.add("integrations.steam", []discord.SlashCommandCreate{steamCommand()}, func(ctx context.Context, x *extension) error {
		steam, err := newSteam(ctx, db, steamKey())
		if err != nil {
			return err
		}
		x.listeners = []listener{configureSteam(ctx, selectedGuild, steam)}
		return nil
	})
	l.add("moderation.honeypot", []discord.SlashCommandCreate{honeypotCommand()}, func(ctx context.Context, x *extension) error {
		honey, err := newHoneypot(ctx, db)
		if err != nil {
			return err
		}
		x.stateMu = &honey.mu
		x.close = honey.close
		x.listeners = configureHoneypot(ctx, selectedGuild, honey)
		return nil
	})
	l.add("community.lobby", []discord.SlashCommandCreate{lobbyCommand()}, func(ctx context.Context, x *extension) error {
		store, err := newLobbyStore(ctx, db)
		if err != nil {
			return err
		}
		runtime := newLobbyRuntime(ctx, selectedGuild, store)
		x.stateMu = runtime
		x.close = runtime.close
		x.ready = func(c *bot.Client) { runtime.ready.Add(1); runtime.reconcile(c) }
		x.listeners = append(runtime.options(), configureLobbySettings(ctx, selectedGuild, store))
		return nil
	})
	l.add("moderation.votekick", []discord.SlashCommandCreate{votekickCommand()}, func(ctx context.Context, x *extension) error {
		rejoin, err := newRejoinBans(ctx, db)
		if err != nil {
			return err
		}
		votes := newVotekickRuntime(ctx, selectedGuild, rejoin)
		x.stateMu = &rejoin.mu
		x.close = votes.close
		x.ready = func(c *bot.Client) { votes.ready.Store(true); votes.resumeBans(c) }
		x.listeners = votes.options()
		return nil
	})
	var client *bot.Client
	var cacheReady atomic.Bool
	opts := []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuilds, gateway.IntentGuildVoiceStates, gateway.IntentGuildMessages, gateway.IntentMessageContent), gateway.WithPresenceOpts(gateway.WithListeningActivity("Use /help to view all commands!"), gateway.WithOnlineStatus(discord.OnlineStatusOnline))),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagGuilds, cache.FlagVoiceStates, cache.FlagMembers), cache.WithMemberCachePolicy(func(member discord.Member) bool {
			// GuildCreate caches members before voice states. Prune after the snapshot.
			return !cacheReady.Load() || client != nil && cachedVoiceChannel(client, member.GuildID, member.User.ID) != 0
		})),
		bot.WithEventListenerFunc(func(event *events.Ready) {
			cacheReady.Store(false)
			l.ready(nil)
			l.dispatch(event)
			select {
			case readyGuilds <- event.Guilds:
			default:
			}
		}),
		bot.WithEventListenerFunc(func(event *events.GuildsReady) {
			cacheReady.Store(true)
			event.Client().Caches.MemberCache().RemoveIf(func(guild snowflake.ID, member discord.Member) bool {
				return cachedVoiceChannel(event.Client(), guild, member.User.ID) == 0
			})
			if production || selectedGuild() != 0 {
				l.ready(event.Client())
			}
		}),
		bot.WithEventListenerFunc(func(e *events.GuildVoiceStateUpdate) {
			if e.VoiceState.ChannelID == nil {
				e.Client().Caches.RemoveMember(e.VoiceState.GuildID, e.VoiceState.UserID)
			}
			l.dispatch(e)
		}),
		bot.WithEventListenerFunc(func(e *events.ApplicationCommandInteractionCreate) { l.dispatch(e) }),
		bot.WithEventListenerFunc(func(e *events.AutocompleteInteractionCreate) { l.dispatch(e) }),
		bot.WithEventListenerFunc(func(e *events.ComponentInteractionCreate) { l.dispatch(e) }),
		bot.WithEventListenerFunc(func(e *events.ModalSubmitInteractionCreate) { l.dispatch(e) }),
		bot.WithEventListenerFunc(func(e *events.MessageCreate) { l.dispatch(e) }),
		pager.listener(),
	}
	opts = append(opts, voiceOpts...)
	healthPath := os.Getenv("SAKAMOTO_HEALTH_FILE")
	updateHealth(healthPath, false)
	defer func() {
		shutdown()
		l.close()
		waitForVoice()
		if client != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client.Close(closeCtx)
		}
	}()
	client, err := disgo.New(token, opts...)
	if err != nil {
		return errors.New("could not initialize Discord client; check the bot token")
	}
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := client.OpenGateway(startup); err != nil {
		return fmt.Errorf("open Discord gateway: %w", err)
	}
	var guildID snowflake.ID
	select {
	case guilds := <-readyGuilds:
		if !production {
			guildID, err = selectTestGuild(configured, guilds)
			if err != nil {
				return err
			}
		}
	case <-startup.Done():
		return fmt.Errorf("wait for Discord's server list: %w", startup.Err())
	}
	selected.Store(uint64(guildID))
	if cacheReady.Load() {
		l.ready(client)
	}
	commands := l.commands()
	synced, err := registerCommands(startup, client.Rest, client.ApplicationID, guildID, commands)
	if err != nil {
		return fmt.Errorf("register application commands: %w", err)
	}
	if len(synced) != len(commands) {
		return errors.New("Discord did not return the full command catalogue")
	}
	for _, command := range commands {
		slog.Info("Registered Sakamoto command", "guild_id", guildID, "command", "/"+command.Name)
	}
	slog.Info("Sakamoto is ready")
	if healthPath == "" {
		<-ctx.Done()
		return nil
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	monitorHealth(ctx, healthPath, func() bool { return client.Gateway.Status() == gateway.StatusReady }, ticker.C)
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
