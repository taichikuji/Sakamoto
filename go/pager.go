package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type pageView struct {
	mu      sync.Mutex
	owner   snowflake.ID
	pages   []discord.Embed
	index   int
	expired bool
	timer   *time.Timer
	denied  string
	arrows  bool
}

func (v *pageView) ownerError() string {
	if v.denied != "" {
		return v.denied
	}
	return "Run `/help` to open your own pages."
}

func (v *pageView) components(key string) []discord.LayoutComponent {
	previous := discord.NewSecondaryButton("Previous", key+":prev").WithDisabled(v.expired || v.index == 0)
	next := discord.NewSecondaryButton("Next", key+":next").WithDisabled(v.expired || v.index == len(v.pages)-1)
	if v.arrows {
		previous = previous.WithEmoji(discord.ComponentEmoji{Name: "⬅️"})
		next = next.WithEmoji(discord.ComponentEmoji{Name: "➡️"})
	}
	return []discord.LayoutComponent{discord.NewActionRow(
		previous, next,
	)}
}

type messagePager struct {
	mu     sync.Mutex
	views  map[string]*pageView
	guild  func() snowflake.ID
	ctx    context.Context
	closed bool
}

func newMessagePager(ctx context.Context, guild func() snowflake.ID) *messagePager {
	p := &messagePager{views: make(map[string]*pageView), guild: guild, ctx: ctx}
	context.AfterFunc(ctx, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.closed = true
		for key, v := range p.views {
			if v.timer != nil {
				v.timer.Stop()
			}
			delete(p.views, key)
		}
	})
	return p
}
func (p *messagePager) show(ctx context.Context, e *events.ApplicationCommandInteractionCreate, pages []discord.Embed, lifetime time.Duration, denied string, post func(discord.MessageCreate) error, edit func(discord.MessageUpdate) error) error {
	if len(pages) == 0 {
		return nil
	}
	message := discord.MessageCreate{Embeds: pages[:1], AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}
	if len(pages) == 1 {
		return post(message)
	}
	prefix := "help"
	if denied != "" {
		prefix = "anilist"
	}
	key := prefix + ":" + e.ID().String()
	view := &pageView{owner: e.User().ID, pages: pages, denied: denied, arrows: denied != ""}
	message.Components = view.components(key)
	p.mu.Lock()
	if p.closed || ctx.Err() != nil {
		p.mu.Unlock()
		return context.Canceled
	}
	p.views[key] = view
	p.mu.Unlock()
	if err := post(message); err != nil {
		p.mu.Lock()
		delete(p.views, key)
		p.mu.Unlock()
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || ctx.Err() != nil {
		delete(p.views, key)
		return context.Canceled
	}
	view.timer = time.AfterFunc(lifetime, func() {
		view.mu.Lock()
		defer view.mu.Unlock()
		view.expired = true
		components := view.components(key)
		p.mu.Lock()
		delete(p.views, key)
		p.mu.Unlock()
		if edit != nil {
			_ = edit(discord.MessageUpdate{Components: &components})
			return
		}
		update, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Components: &components}, rest.WithCtx(update))
	})
	return nil
}
func (p *messagePager) listener() bot.ConfigOpt {
	return bot.WithEventListenerFunc(func(e *events.ComponentInteractionCreate) {
		if p.ctx.Err() != nil || e.GuildID() == nil || p.guild() == 0 || *e.GuildID() != p.guild() {
			return
		}
		parts := strings.Split(e.Data.CustomID(), ":")
		if len(parts) != 3 || (parts[0] != "help" && parts[0] != "anilist") || (parts[2] != "prev" && parts[2] != "next") {
			return
		}
		key := strings.Join(parts[:2], ":")
		p.mu.Lock()
		view := p.views[key]
		p.mu.Unlock()
		if view == nil {
			if parts[0] == "help" {
				_ = e.CreateMessage(discord.MessageCreate{Content: "Run `/help` to open new pages.", Flags: discord.MessageFlagEphemeral})
			}
			return
		}
		step := 1
		if parts[2] == "prev" {
			step = -1
		}
		_ = view.turn(e, key, step)
	})
}

func (v *pageView) turn(e *events.ComponentInteractionCreate, key string, step int) error {
	started := time.Now()
	v.mu.Lock()
	locked := time.Now()
	defer func() {
		response := time.Since(locked)
		v.mu.Unlock()
		// Only timings and the command family: no user, token or search data.
		slog.Info("Page button response timing", "command", strings.SplitN(key, ":", 2)[0],
			"queue", locked.Sub(started).Round(time.Microsecond),
			"response", response.Round(time.Microsecond))
	}()
	if e.User().ID != v.owner {
		return e.CreateMessage(discord.MessageCreate{Content: v.ownerError(), Flags: discord.MessageFlagEphemeral})
	}
	if v.expired {
		return e.CreateMessage(discord.MessageCreate{Content: "Run `/help` to open new pages.", Flags: discord.MessageFlagEphemeral})
	}
	v.index = max(0, min(len(v.pages)-1, v.index+step))
	embeds := []discord.Embed{v.pages[v.index]}
	components := v.components(key)
	return e.UpdateMessage(discord.MessageUpdate{Embeds: &embeds, Components: &components})
}
