package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func loaderCommands() []discord.SlashCommandCreate {
	var out []discord.SlashCommandCreate
	for _, action := range []string{"Load", "Unload", "Reload"} {
		description := "Loaded extension path relative to `extensions.`."
		if action == "Load" {
			description = "Extension path relative to `extensions.`, such as `audio.music`."
		}
		out = append(out, discord.SlashCommandCreate{Name: strings.ToLower(action), Description: action + " an extension.", Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionString{Name: "extension", Description: description, Required: true},
		}})
	}
	return out
}

type listener func(any)

func listen[T any](fn func(T)) listener {
	return func(event any) {
		if e, ok := event.(T); ok {
			fn(e)
		}
	}
}

// A reload replaces one compiled extension's handlers and owned resources.
// The gateway, database and playback sessions outlive individual extensions.
type extension struct {
	listeners []listener
	stateMu   sync.Locker
	cancel    context.CancelFunc
	close     func()
	ready     func(*bot.Client)
}

type module struct {
	name     string
	commands []discord.SlashCommandCreate
	setup    func(context.Context, *extension) error
	active   atomic.Pointer[extension]
}

type loader struct {
	ctx     context.Context
	mu      sync.Mutex
	workers sync.WaitGroup
	closed  bool
	modules []*module
	client  *bot.Client
}

func (l *loader) add(name string, commands []discord.SlashCommandCreate, setup func(context.Context, *extension) error) {
	m := &module{name: name, commands: commands, setup: setup}
	l.modules = append(l.modules, m)
	if err := l.start(m); err != nil {
		slog.Warn("Extension unavailable", "extension", name)
	}
}

func (l *loader) start(m *module) error {
	ctx, cancel := context.WithCancel(l.ctx)
	next := &extension{cancel: cancel}
	// Do not let an old worker commit a settings change or a rejoin ban
	// after the replacement has read its SQLite snapshot.
	old := m.active.Load()
	if old != nil && old.stateMu != nil {
		old.stateMu.Lock()
	}
	err := m.setup(ctx, next)
	if old != nil {
		if err == nil {
			old.cancel()
		}
		if old.stateMu != nil {
			old.stateMu.Unlock()
		}
	}
	if err != nil {
		cancel()
		return err
	}
	// Keep the catalogue stable for concurrent /sync while old jobs drain.
	if old != nil && old.close != nil {
		old.close()
	}
	m.active.Store(next)
	if next.ready != nil && l.client != nil {
		next.ready(l.client)
	}
	return nil
}

func (m *module) stop() {
	if old := m.active.Swap(nil); old != nil {
		old.cancel()
		if old.close != nil {
			old.close()
		}
	}
}

func (l *loader) close() {
	l.mu.Lock()
	l.closed = true
	for _, m := range l.modules {
		m.stop()
	}
	l.mu.Unlock()
	l.workers.Wait()
}

func (l *loader) ready(c *bot.Client) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.client == c {
		return
	}
	l.client = c
	if c == nil {
		return
	}
	for _, m := range l.modules {
		if x := m.active.Load(); x != nil && x.ready != nil {
			x.ready(c)
		}
	}
}

func (l *loader) commands() []discord.SlashCommandCreate {
	var out []discord.SlashCommandCreate
	for _, m := range l.modules {
		if m.active.Load() != nil {
			out = append(out, m.commands...)
		}
	}
	return out
}

func (l *loader) dispatch(event any) {
	for _, m := range l.modules {
		if x := m.active.Load(); x != nil {
			for _, fn := range x.listeners {
				fn(event)
			}
		}
	}
}

func (l *loader) change(action, name string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var m *module
	for _, candidate := range l.modules {
		if candidate.name == name {
			m = candidate
			break
		}
	}
	loaded := m != nil && m.active.Load() != nil
	switch action {
	case "unload":
		if !loaded {
			return fmt.Sprintf(":information_source: Extension '%s' is not loaded.", name)
		}
		m.stop()
		return fmt.Sprintf(":white_check_mark: Unloaded extension '%s' successfully.", name)
	case "reload":
		if !loaded {
			return fmt.Sprintf(":x: Extension '%s' is not loaded.", name)
		}
	case "load":
		if loaded {
			return fmt.Sprintf(":information_source: Extension '%s' is already loaded.", name)
		}
		if name == "audio._audio_engine" {
			return fmt.Sprintf(":x: Extension '%s' does not have a setup function.", name)
		}
	default:
		return ""
	}
	if m == nil || name == "" {
		return fmt.Sprintf(":x: Extension '%s' not found.", name)
	}
	if l.closed || l.ctx.Err() != nil || l.start(m) != nil {
		return fmt.Sprintf(":x: Extension '%s' failed to %s due to an error.", name, action)
	}
	verb := "Loaded"
	if action == "reload" {
		verb = "Reloaded"
	}
	return fmt.Sprintf(":white_check_mark: %s extension '%s' successfully.", verb, name)
}

func (l *loader) authorizedChange(allowed bool, action, name string) string {
	if !allowed {
		return ":x: Only the bot owner can run this command."
	}
	return l.change(action, name)
}

func (l *loader) handler(guild func() snowflake.ID, owners *applicationOwners) listener {
	return listen(func(e *events.ApplicationCommandInteractionCreate) {
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if !ok || e.GuildID() == nil || guild() == 0 || *e.GuildID() != guild() || l.ctx.Err() != nil {
			return
		}
		action := data.CommandName()
		if action != "load" && action != "reload" && action != "unload" {
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.closed {
			return
		}
		l.workers.Go(func() {
			outcome := trackCommand(e)
			defer outcome.finish(false)
			ctx, cancel := context.WithTimeout(l.ctx, 30*time.Second)
			defer cancel()
			if e.DeferCreateMessage(true, rest.WithCtx(ctx)) != nil {
				return
			}
			allowed, err := owners.allowed(ctx, e.Client().Rest, e.User().ID)
			message := ":x: Could not verify the bot owner. Try again later."
			if err == nil {
				message = l.authorizedChange(allowed, action, data.String("extension"))
			}
			_, err = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(ctx))
			outcome.finish(err == nil && allowed)
		})
	})
}
