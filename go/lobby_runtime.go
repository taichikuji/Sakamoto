package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type lobbyRuntime struct {
	ctx          context.Context
	guild        func() snowflake.ID
	store        *lobbyStore
	mu           sync.Mutex
	closed       bool
	workers      sync.WaitGroup
	ops          sync.Mutex
	ready        atomic.Uint64
	reconciled   uint64
	reservations map[[2]snowflake.ID]snowflake.ID
}

func newLobbyRuntime(ctx context.Context, guild func() snowflake.ID, store *lobbyStore) *lobbyRuntime {
	return &lobbyRuntime{ctx: ctx, guild: guild, store: store, reservations: make(map[[2]snowflake.ID]snowflake.ID)}
}
func (r *lobbyRuntime) spawn(job func(context.Context)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.ctx.Err() != nil {
		return false
	}
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		work, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		defer cancel()
		job(work)
	}()
	return true
}

// Hold the three existing write paths while the loader reads the replacement
// snapshot. Room operations take ops before store.mu. Controls never acquire
// another lock while holding their own.
func (r *lobbyRuntime) Lock() {
	r.ops.Lock()
	r.store.mu.Lock()
	for _, v := range r.store.controls {
		v.mu.Lock()
	}
}
func (r *lobbyRuntime) Unlock() {
	for _, v := range r.store.controls {
		v.mu.Unlock()
	}
	r.store.mu.Unlock()
	r.ops.Unlock()
}
func (r *lobbyRuntime) close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.workers.Wait()
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	for _, v := range r.store.controls {
		v.closed.Store(true)
	}
}
func (r *lobbyRuntime) options() []listener {
	return []listener{
		listen(func(e *events.GuildVoiceStateUpdate) {
			if r.ready.Load() == 0 || !allowsGuild(r.guild(), e.VoiceState.GuildID) {
				return
			}
			before, after := voiceChannelID(e.OldVoiceState), voiceChannelID(e.VoiceState)
			if before == after {
				return
			}
			r.spawn(func(ctx context.Context) {
				if err := r.voiceUpdate(ctx, e.Client(), e.VoiceState.GuildID, e.Member, before, after); err != nil && r.ctx.Err() == nil {
					slog.Warn("Temporary Lobby update failed", "error", err)
				}
			})
		}),
		listen(func(e *events.ComponentInteractionCreate) { r.component(e) }),
		listen(func(e *events.ModalSubmitInteractionCreate) { r.rename(e) }),
	}
}
func voiceChannelID(state discord.VoiceState) snowflake.ID {
	if state.ChannelID == nil {
		return 0
	}
	return *state.ChannelID
}
func cachedVoiceChannel(client *bot.Client, guild, user snowflake.ID) snowflake.ID {
	state, ok := client.Caches.VoiceState(guild, user)
	if !ok {
		return 0
	}
	return voiceChannelID(state)
}
func lobbyEmpty(client *bot.Client, guild, channel snowflake.ID) bool {
	for state := range client.Caches.VoiceStates(guild) {
		if voiceChannelID(state) == channel {
			return false
		}
	}
	return true
}

func (r *lobbyRuntime) reconcile(client *bot.Client) {
	if r.ready.Load() == 0 || !production && r.guild() == 0 {
		return
	}
	r.spawn(func(ctx context.Context) {
		r.ops.Lock()
		defer r.ops.Unlock()
		generation := r.ready.Load()
		if generation == r.reconciled || ctx.Err() != nil {
			return
		}
		r.store.mu.Lock()
		ids := make([]snowflake.ID, 0, len(r.store.active))
		for id := range r.store.active {
			ids = append(ids, id)
		}
		r.store.mu.Unlock()
		for _, id := range ids {
			if err := r.cleanup(ctx, client, id); err != nil && r.ctx.Err() == nil {
				slog.Warn("Could not reconcile Temporary Lobby", "channel_id", id)
			}
		}
		if ctx.Err() == nil {
			r.reconciled = generation
			slog.Info("Temporary Lobby cache reconciliation finished", "generation", generation)
		}
	})
}
func (r *lobbyRuntime) cleanup(ctx context.Context, client *bot.Client, id snowflake.ID) error {
	if !r.store.tracked(id) || ctx.Err() != nil {
		return ctx.Err()
	}
	value, err := client.Rest.GetChannel(id, rest.WithCtx(ctx))
	if err != nil {
		if status, _, _ := discordFailure(err); status == 404 {
			return r.store.untrack(ctx, id)
		}
		return err
	}
	channel, ok := value.(discord.GuildAudioChannel)
	if !ok || !allowsGuild(r.guild(), channel.GuildID()) {
		return errors.New("tracked lobby is not an audio channel in the expected guild")
	}
	if control := r.store.control(id); control != nil && control.guild != channel.GuildID() {
		return errors.New("tracked lobby guild changed")
	}
	if _, cached := client.Caches.Guild(channel.GuildID()); production && !cached {
		return errors.New("lobby guild is unavailable")
	}
	if !lobbyEmpty(client, channel.GuildID(), id) {
		return nil
	}
	return deleteTemporaryLobby(ctx, client.Rest, r.store, id)
}
func (r *lobbyRuntime) voiceUpdate(ctx context.Context, client *bot.Client, guild snowflake.ID, member discord.Member, before, after snowflake.ID) error {
	r.ops.Lock()
	defer r.ops.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var cleanupErr error
	if before != 0 && r.store.tracked(before) {
		cleanupErr = r.cleanup(ctx, client, before)
	}
	key := [2]snowflake.ID{guild, member.User.ID}
	generator := r.store.generator(guild)
	if after != generator || after == 0 {
		if pending := r.reservations[key]; pending != 0 && pending != before {
			cleanupErr = errors.Join(cleanupErr, r.cleanup(ctx, client, pending))
		}
		delete(r.reservations, key)
		return cleanupErr
	}
	if member.User.ID == 0 || member.User.Bot || cachedVoiceChannel(client, guild, member.User.ID) != generator {
		return cleanupErr
	}
	if room := r.reservations[key]; room != 0 && r.store.tracked(room) {
		return cleanupErr
	}
	value, err := client.Rest.GetChannel(generator, rest.WithCtx(ctx))
	if err != nil {
		return err
	}
	channel, ok := value.(discord.GuildAudioChannel)
	if !ok || channel.GuildID() != guild {
		return errors.New("generator is not in the expected guild")
	}
	id, err := createTemporaryLobby(ctx, client.Rest, r.store, member, channel, func() bool {
		return r.store.generator(guild) == generator && cachedVoiceChannel(client, guild, member.User.ID) == generator
	}, func(id snowflake.ID) bool { return lobbyEmpty(client, guild, id) }, func(id snowflake.ID) error {
		_, err := client.Rest.CreateMessage(id, lobbyControlMessage(member.User.ID, id, false), rest.WithCtx(ctx))
		return err
	})
	if id != 0 {
		r.reservations[key] = id
	}
	return errors.Join(cleanupErr, err)
}

func lobbyControlID(customID string) (snowflake.ID, string, bool) {
	parts := strings.Split(customID, ":")
	if len(parts) != 3 || parts[0] != "lobby" {
		return 0, "", false
	}
	id, err := snowflake.Parse(parts[1])
	return id, parts[2], err == nil && id != 0
}
func (r *lobbyRuntime) owned(id, guild, user snowflake.ID) (*lobbyControls, string) {
	v := r.store.control(id)
	if v == nil || v.closed.Load() || v.guild != guild {
		return nil, ":x: This temporary channel is no longer available."
	}
	if v.owner != user {
		return nil, ":x: You don't own this channel!"
	}
	return v, ""
}
func (r *lobbyRuntime) component(e *events.ComponentInteractionCreate) {
	if r.ctx.Err() != nil || e.GuildID() == nil || !allowsGuild(r.guild(), *e.GuildID()) {
		return
	}
	id, action, ok := lobbyControlID(e.Data.CustomID())
	if !ok || (action != "lock" && action != "unlock" && action != "rename") {
		return
	}
	v, denied := r.owned(id, *e.GuildID(), e.User().ID)
	if denied != "" {
		_ = e.CreateMessage(discord.MessageCreate{Content: denied, Flags: discord.MessageFlagEphemeral})
		return
	}
	if action == "rename" {
		_ = e.Modal(lobbyRenameModal(id))
		return
	}
	r.spawn(func(ctx context.Context) {
		if e.DeferUpdateMessage(rest.WithCtx(ctx)) != nil {
			return
		}
		err := v.setLocked(ctx, e.Client().Rest, action == "lock")
		v.mu.Lock()
		components := lobbyButtons(id, v.locked)
		v.mu.Unlock()
		_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Components: &components}, rest.WithCtx(ctx))
		text := ":lock: Channel locked."
		if action == "unlock" {
			text = ":unlock: Channel unlocked."
		}
		if err != nil {
			text = ":x: Could not change this channel's lock. Please try again later."
		}
		_, _ = e.Client().Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{Content: text, Flags: discord.MessageFlagEphemeral}, rest.WithCtx(ctx))
	})
}
func (r *lobbyRuntime) rename(e *events.ModalSubmitInteractionCreate) {
	if r.ctx.Err() != nil || e.GuildID() == nil || !allowsGuild(r.guild(), *e.GuildID()) {
		return
	}
	id, action, ok := lobbyControlID(e.Data.CustomID)
	if !ok || action != "name" {
		return
	}
	v, denied := r.owned(id, *e.GuildID(), e.User().ID)
	if denied != "" {
		_ = e.CreateMessage(discord.MessageCreate{Content: denied, Flags: discord.MessageFlagEphemeral})
		return
	}
	name := e.Data.Text("name")
	if utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 100 {
		_ = e.CreateMessage(discord.MessageCreate{Content: ":x: Channel names must be between 1 and 100 characters.", Flags: discord.MessageFlagEphemeral})
		return
	}
	r.spawn(func(ctx context.Context) {
		if e.DeferCreateMessage(true, rest.WithCtx(ctx)) != nil {
			return
		}
		v.mu.Lock()
		var err error
		if v.closed.Load() {
			err = errors.New("lobby closed")
		} else {
			_, err = e.Client().Rest.UpdateChannel(id, discord.GuildVoiceChannelUpdate{Name: &name}, rest.WithCtx(ctx))
		}
		v.mu.Unlock()
		text := fmt.Sprintf(":white_check_mark: Renamed to **%s**", name)
		if err != nil {
			text = ":x: Could not rename this channel. Please try again later."
		}
		_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &text, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(ctx))
	})
}
