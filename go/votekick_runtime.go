package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type banTimer struct {
	record *rejoinBan
	timer  *time.Timer
}
type votekickRuntime struct {
	ctx                            context.Context
	cancel                         context.CancelFunc
	guild                          func() snowflake.ID
	bans                           *rejoinBans
	mu                             sync.Mutex
	closed                         bool
	workers                        sync.WaitGroup
	ready                          atomic.Bool
	votes                          map[[2]snowflake.ID]*voiceVote
	byID                           map[snowflake.ID]*voiceVote
	banTimers                      map[[2]snowflake.ID]*banTimer
	inactivity, banDuration, retry time.Duration
	disconnect                     func(context.Context, *bot.Client, snowflake.ID, snowflake.ID) error
}

func newVotekickRuntime(ctx context.Context, guild func() snowflake.ID, bans *rejoinBans) *votekickRuntime {
	ctx, cancel := context.WithCancel(ctx)
	r := &votekickRuntime{ctx: ctx, cancel: cancel, guild: guild, bans: bans, votes: make(map[[2]snowflake.ID]*voiceVote), byID: make(map[snowflake.ID]*voiceVote), banTimers: make(map[[2]snowflake.ID]*banTimer), inactivity: time.Minute, banDuration: time.Minute, retry: time.Minute}
	r.disconnect = func(ctx context.Context, _ *bot.Client, _, _ snowflake.ID) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Info("Simulated Voice Votekick disconnect; no member moved")
		return nil
	}
	return r
}
func (r *votekickRuntime) spawn(job func(context.Context)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.ctx.Err() != nil {
		return false
	}
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		defer cancel()
		job(ctx)
	}()
	return true
}
func (r *votekickRuntime) release(v *voiceVote) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := [2]snowflake.ID{v.guild, v.target}
	if r.votes[key] == v {
		delete(r.votes, key)
	}
	if r.byID[v.id] == v {
		delete(r.byID, v.id)
	}
}
func (r *votekickRuntime) reserve(v *voiceVote) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := [2]snowflake.ID{v.guild, v.target}
	if r.closed || r.ctx.Err() != nil || r.votes[key] != nil {
		return false
	}
	r.votes[key] = v
	r.byID[v.id] = v
	return true
}
func (r *votekickRuntime) close() {
	r.cancel()
	r.ready.Store(true) // A closed feature must not leave the warm-up cache policy enabled.
	r.mu.Lock()
	r.closed = true
	for _, job := range r.banTimers {
		job.timer.Stop()
	}
	r.banTimers = make(map[[2]snowflake.ID]*banTimer)
	views := make([]*voiceVote, 0, len(r.votes))
	for _, v := range r.votes {
		views = append(views, v)
	}
	r.votes = make(map[[2]snowflake.ID]*voiceVote)
	r.byID = make(map[snowflake.ID]*voiceVote)
	r.mu.Unlock()
	for _, v := range views {
		v.mu.Lock()
		if v.timer != nil {
			v.timer.Stop()
		}
		v.epoch++
		v.mu.Unlock()
	}
	r.bans.close()
	r.workers.Wait()
	// Retire unfinished cards on graceful shutdown, without claiming completion
	// of a cancelled slash command or performing any moderation action.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 3*time.Second)
	defer cancel()
	var updates sync.WaitGroup
	for _, v := range views {
		updates.Go(func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			if !v.ended {
				v.finish("expired", true)
			}
			if v.update != nil {
				_ = v.update(ctx, v.embed, voteButtons(v.id, true))
			}
		})
	}
	updates.Wait()
}

type simulatedVotePermissions struct{ rejoinBanAPI }

func (simulatedVotePermissions) UpdatePermissionOverwrite(snowflake.ID, snowflake.ID, discord.PermissionOverwriteUpdate, ...rest.RequestOpt) error {
	slog.Info("Simulated Temporary Rejoin Ban; no permission changed")
	return nil
}
func (simulatedVotePermissions) DeletePermissionOverwrite(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error {
	return nil
}
func (r *votekickRuntime) scheduleBan(api rejoinBanAPI, record *rejoinBan, delay time.Duration) {
	if record == nil {
		return
	}
	r.bans.mu.Lock()
	defer r.bans.mu.Unlock()
	key := [2]snowflake.ID{record.channel, record.member}
	if r.bans.closed || r.bans.records[key] != record {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.ctx.Err() != nil || !r.ready.Load() || r.guild() == 0 {
		return
	}
	if old, ok := r.banTimers[key]; ok {
		old.timer.Stop()
	}
	if delay <= 0 {
		delay = max(0, time.Until(time.Unix(0, int64(record.expires*float64(time.Second)))))
	}
	job := &banTimer{record: record}
	job.timer = time.AfterFunc(delay, func() {
		r.mu.Lock()
		if r.closed || r.banTimers[key] != job {
			r.mu.Unlock()
			return
		}
		delete(r.banTimers, key)
		r.mu.Unlock()
		if !r.ready.Load() {
			return
		} // Persisted intent resumes after GuildsReady.
		r.spawn(func(ctx context.Context) {
			if err := r.bans.expire(ctx, api, r.guild(), record); err != nil && r.ctx.Err() == nil {
				slog.Warn("Temporary Rejoin Ban cleanup failed; persisted for retry")
				r.scheduleBan(api, record, r.retry)
			}
		})
	})
	r.banTimers[key] = job
}
func (r *votekickRuntime) resumeBans(client *bot.Client) {
	if !r.ready.Load() || r.guild() == 0 {
		return
	}
	for _, record := range r.bans.pending() {
		r.scheduleBan(simulatedVotePermissions{client.Rest}, record, 0)
	}
}
func (r *votekickRuntime) options(client func() *bot.Client) []bot.ConfigOpt {
	return []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuildVoiceStates)),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagVoiceStates, cache.FlagMembers), cache.WithMemberCachePolicy(func(member discord.Member) bool {
			// SDK GuildCreate adds members before voice states. Retain the supplied
			// snapshot briefly, then prune to voice-only once those states exist.
			if !r.ready.Load() && r.ctx.Err() == nil {
				return true
			}
			c := client()
			return c != nil && cachedVoiceChannel(c, member.GuildID, member.User.ID) != 0
		})),
		bot.WithEventListenerFunc(func(e *events.Ready) {
			if r.ctx.Err() == nil {
				r.ready.Store(false)
			}
		}),
		bot.WithEventListenerFunc(func(e *events.GuildsReady) {
			r.ready.Store(true)
			e.Client().Caches.MemberCache().RemoveIf(func(guild snowflake.ID, member discord.Member) bool {
				return cachedVoiceChannel(e.Client(), guild, member.User.ID) == 0
			})
			r.resumeBans(e.Client())
		}),
		bot.WithEventListenerFunc(func(e *events.GuildVoiceStateUpdate) {
			if e.VoiceState.ChannelID == nil {
				e.Client().Caches.RemoveMember(e.VoiceState.GuildID, e.VoiceState.UserID)
			}
		}),
		bot.WithEventListenerFunc(func(e *events.ApplicationCommandInteractionCreate) {
			data, ok := e.Data.(discord.SlashCommandInteractionData)
			if !ok || data.CommandName() != "votekick" || r.ctx.Err() != nil || e.GuildID() == nil || r.guild() == 0 || *e.GuildID() != r.guild() {
				return
			}
			r.spawn(func(ctx context.Context) { r.start(ctx, e, data) })
		}),
		bot.WithEventListenerFunc(func(e *events.ComponentInteractionCreate) { r.component(e) }),
	}
}

func eligibleVoiceHumans(ctx context.Context, client *bot.Client, guild, channel, target, starter snowflake.ID) (int, error) {
	if starter == 0 || channel == 0 || cachedVoiceChannel(client, guild, starter) != channel {
		return 0, errors.New("starter is not in the voice channel")
	}
	eligible := 1 // The caller's live voice state is known even if a concurrent iterator misses it.
	for state := range client.Caches.VoiceStates(guild) {
		if voiceChannelID(state) != channel || state.UserID == target {
			continue
		}
		if state.UserID == starter {
			continue
		}
		member, ok := client.Caches.Member(guild, state.UserID)
		if !ok {
			value, err := client.Rest.GetMember(guild, state.UserID, rest.WithCtx(ctx))
			if err != nil {
				return 0, err
			}
			if value == nil || value.User.ID != state.UserID {
				return 0, errors.New("voice member metadata unavailable")
			}
			member = *value
			member.GuildID = guild
			client.Caches.AddMember(member)
		}
		if !member.User.Bot {
			eligible++
		}
	}
	return eligible, nil
}
func (r *votekickRuntime) start(ctx context.Context, e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData) {
	outcome := trackCommand(e)
	handed := false
	defer func() {
		if !handed && r.ctx.Err() == nil {
			outcome.finish(false)
		}
	}()
	private := func(text string) {
		_ = e.CreateMessage(discord.MessageCreate{Content: text, Flags: discord.MessageFlagEphemeral, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(ctx))
	}
	if !r.ready.Load() {
		private(":x: Voice state is not ready. Please try again later.")
		return
	}
	target, present := data.OptMember("member")
	if !present {
		private(":x: You must choose a member of this server.")
		return
	}
	if target.User.ID == 0 {
		target.User = data.User("member")
	}
	if target.User.ID == 0 {
		private(":x: You must choose a member of this server.")
		return
	}
	guild, starter := *e.GuildID(), e.User().ID
	channel := cachedVoiceChannel(e.Client(), guild, starter)
	state := voteStart{guild: guild, callerMember: e.Member() != nil, callerVoice: channel, targetVoice: cachedVoiceChannel(e.Client(), guild, target.User.ID), caller: starter, target: target.User.ID, targetBot: target.User.Bot}
	if text := voteStartError(state); text != "" {
		private(text)
		return
	}
	v := newVoiceVote(e.ID(), guild, channel, target.User.ID, starter, target.EffectiveName(), 0)
	if !r.reserve(v) {
		state.duplicate = true
		private(voteStartError(state))
		return
	}
	defer func() {
		if !handed {
			v.mu.Lock()
			v.finish("ended", false)
			v.mu.Unlock()
			r.release(v)
		}
	}()
	lookup, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
	eligible, err := eligibleVoiceHumans(lookup, e.Client(), guild, channel, target.User.ID, starter)
	stop()
	if err != nil {
		private(":x: Could not read the voice channel members. Please try again later.")
		return
	}
	state.callerVoice = cachedVoiceChannel(e.Client(), guild, starter)
	state.targetVoice = cachedVoiceChannel(e.Client(), guild, target.User.ID)
	if text := voteStartError(state); text != "" {
		private(text)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.required = voteQuorum(eligible)
	v.embed = voteInitialEmbed(target.EffectiveName(), starter, v.required)
	if e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{v.embed}, Components: voteButtons(v.id, false)}, rest.WithCtx(ctx)) != nil {
		return
	}
	message, err := e.Client().Rest.GetInteractionResponse(e.ApplicationID(), e.Token(), rest.WithCtx(ctx))
	if err != nil {
		embed := v.finish("ended", false)
		embeds := []discord.Embed{embed}
		components := voteButtons(v.id, true)
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Embeds: &embeds, Components: &components}, rest.WithCtx(cleanup))
		return
	}
	v.update = func(ctx context.Context, embed discord.Embed, components []discord.LayoutComponent) error {
		embeds := []discord.Embed{embed}
		_, err := e.Client().Rest.UpdateMessage(message.ChannelID, message.ID, discord.MessageUpdate{Embeds: &embeds, Components: &components}, rest.WithCtx(ctx))
		return err
	}
	v.outcome = outcome
	r.touchLocked(v)
	handed = true
}
func (r *votekickRuntime) touchLocked(v *voiceVote) {
	if v.timer != nil {
		v.timer.Stop()
	}
	v.epoch++
	epoch := v.epoch
	v.timer = time.AfterFunc(r.inactivity, func() { r.spawn(func(ctx context.Context) { r.expireVote(ctx, v, epoch) }) })
}
func (r *votekickRuntime) expireVote(ctx context.Context, v *voiceVote, epoch uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ended || v.epoch != epoch {
		return
	}
	embed := v.finish("expired", true)
	if v.outcome != nil {
		v.outcome.finish(true)
	}
	if v.update != nil {
		_ = v.update(ctx, embed, voteButtons(v.id, true))
	}
	r.release(v)
}
func (r *votekickRuntime) component(e *events.ComponentInteractionCreate) {
	if r.ctx.Err() != nil || e.GuildID() == nil || r.guild() == 0 || *e.GuildID() != r.guild() {
		return
	}
	parts := strings.Split(e.Data.CustomID(), ":")
	if len(parts) != 3 || parts[0] != "votekick" || (parts[2] != "yes" && parts[2] != "no") {
		return
	}
	id, err := snowflake.Parse(parts[1])
	if err != nil {
		return
	}
	r.mu.Lock()
	v := r.byID[id]
	r.mu.Unlock()
	if v == nil {
		_ = e.CreateMessage(discord.MessageCreate{Content: "This votekick has ended.", Flags: discord.MessageFlagEphemeral})
		return
	}
	r.spawn(func(ctx context.Context) {
		if e.DeferUpdateMessage(rest.WithCtx(ctx)) != nil {
			return
		}
		r.ballot(ctx, e, v, parts[2] == "yes")
	})
}
func (r *votekickRuntime) ballot(ctx context.Context, e *events.ComponentInteractionCreate, v *voiceVote, yes bool) {
	v.mu.Lock()
	user := snowflake.ID(0)
	if e.Member() != nil {
		user = e.User().ID
	}
	denied := v.voterError(user, cachedVoiceChannel(e.Client(), v.guild, user), cachedVoiceChannel(e.Client(), v.guild, v.target))
	if denied != "" {
		v.mu.Unlock()
		_, _ = e.Client().Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{Content: denied, Flags: discord.MessageFlagEphemeral}, rest.WithCtx(ctx))
		return
	}
	v.ballot(user, yes)
	if !yes || len(v.yes) < v.required {
		r.touchLocked(v)
		if v.update != nil {
			_ = v.update(ctx, v.embed, voteButtons(v.id, false))
		}
		v.mu.Unlock()
		return
	}
	v.ended = true
	v.epoch++
	if v.timer != nil {
		v.timer.Stop()
	}
	if v.outcome != nil {
		v.outcome.finish(true)
	}
	if v.update != nil {
		_ = v.update(ctx, v.embed, voteButtons(v.id, true))
	}
	v.mu.Unlock()
	removed := false
	defer func() {
		v.mu.Lock()
		status := "ended"
		if removed {
			status = "passed"
		}
		embed := v.finish(status, true)
		if v.update != nil {
			_ = v.update(ctx, embed, voteButtons(v.id, true))
		}
		v.mu.Unlock()
		r.release(v)
	}()
	if cachedVoiceChannel(e.Client(), v.guild, v.target) != v.channel {
		return
	}
	if err := r.disconnect(ctx, e.Client(), v.guild, v.target); err != nil {
		slog.Warn("Voice Votekick removal failed")
		return
	}
	removed = true
	api := simulatedVotePermissions{e.Client().Rest}
	record, err := r.bans.apply(ctx, api, v.guild, v.channel, v.target, time.Now().Add(r.banDuration))
	if record != nil {
		r.scheduleBan(api, record, 0)
	}
	if err != nil && r.ctx.Err() == nil {
		slog.Warn("Temporary Rejoin Ban setup failed; persisted cleanup retained where available")
	}
}
