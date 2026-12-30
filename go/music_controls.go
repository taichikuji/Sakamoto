//go:build voicesmoke

package main

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type musicView struct {
	id               string
	channel, message snowflake.ID
	client           *bot.Client
	epoch            uint64
	timer            *time.Timer
}

func (m *musicPlayback) close() {
	m.mu.Lock()
	m.closed = true
	m.cancel()
	run := m.active
	for id, view := range m.views {
		if view.timer != nil {
			view.timer.Stop()
		}
		delete(m.views, id)
	}
	m.mu.Unlock()
	if run != nil {
		m.slot.cancelIfCurrent(run.done)
		<-run.done
	}
	m.jobs.Wait()
	m.http.CloseIdleConnections()
}

func (m *musicPlayback) queueSnapshot(skipped *musicTrack) discord.Embed {
	if run := m.currentRun(); run != nil {
		current, queued, paused := run.snapshot()
		return musicQueueEmbed(current, queued, paused, skipped)
	}
	return musicQueueEmbed(nil, nil, false, nil)
}

func (m *musicPlayback) refreshTimerLocked(view *musicView) {
	view.epoch++
	epoch := view.epoch
	if view.timer != nil {
		view.timer.Stop()
	}
	view.timer = time.AfterFunc(10*time.Minute, func() { m.expireView(view, epoch) })
}
func (m *musicPlayback) expireView(view *musicView, epoch uint64) {
	m.mu.Lock()
	if m.closed || m.ctx.Err() != nil || m.views[view.id] != view || view.epoch != epoch {
		m.mu.Unlock()
		return
	}
	delete(m.views, view.id)
	if view.timer != nil {
		view.timer.Stop()
		view.timer = nil
	}
	target := *view
	m.jobs.Add(1)
	m.mu.Unlock()
	defer m.jobs.Done()
	edit, cancel := context.WithTimeout(m.ctx, 3*time.Second)
	defer cancel()
	components := musicQueueButtons(view.id, true)
	_, _ = target.client.Rest.UpdateMessage(target.channel, target.message, discord.MessageUpdate{Components: &components}, rest.WithCtx(edit))
}

func (m *musicPlayback) showQueue(e *events.ApplicationCommandInteractionCreate) (bool, error) {
	reply, cancel := context.WithTimeout(m.ctx, 2500*time.Millisecond)
	defer cancel()
	var current *musicTrack
	var queued []*musicTrack
	var paused bool
	if run := m.currentRun(); run != nil {
		current, queued, paused = run.snapshot()
	}
	if current == nil && len(queued) == 0 {
		return false, e.CreateMessage(discord.MessageCreate{Content: "The music queue is empty."}, rest.WithCtx(reply))
	}
	view := &musicView{id: rand.Text(), channel: e.Channel().ID(), client: e.Client()}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false, context.Canceled
	}
	m.views[view.id] = view
	m.mu.Unlock()
	message := discord.MessageCreate{Embeds: []discord.Embed{musicQueueEmbed(current, queued, paused, nil)}, Components: musicQueueButtons(view.id, false), AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}
	if err := e.CreateMessage(message, rest.WithCtx(reply)); err != nil {
		m.removeView(view)
		return false, err
	}
	fetch, stop := context.WithTimeout(m.ctx, 3*time.Second)
	defer stop()
	original, err := e.Client().Rest.GetInteractionResponse(e.ApplicationID(), e.Token(), rest.WithCtx(fetch))
	if err != nil {
		m.removeView(view)
		components := musicQueueButtons(view.id, true)
		retire, cancel := context.WithTimeout(m.ctx, 3*time.Second)
		defer cancel()
		_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Components: &components}, rest.WithCtx(retire))
		return false, err
	}
	m.mu.Lock()
	if m.views[view.id] == view && !m.closed {
		view.message = original.ID
		m.refreshTimerLocked(view)
	}
	m.mu.Unlock()
	return true, nil
}
func (m *musicPlayback) removeView(view *musicView) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.views[view.id] == view {
		delete(m.views, view.id)
		if view.timer != nil {
			view.timer.Stop()
		}
	}
}
func (m *musicPlayback) editView(view *musicView, skipped *musicTrack, disabled bool) {
	m.mu.Lock()
	target := *view
	m.mu.Unlock()
	edit, cancel := context.WithTimeout(m.ctx, 3*time.Second)
	defer cancel()
	components := musicQueueButtons(view.id, disabled)
	embeds := []discord.Embed{m.queueSnapshot(skipped)}
	_, _ = target.client.Rest.UpdateMessage(target.channel, target.message, discord.MessageUpdate{Embeds: &embeds, Components: &components}, rest.WithCtx(edit))
}

func (m *musicPlayback) component(e *events.ComponentInteractionCreate, guild snowflake.ID) {
	parts := strings.Split(e.Data.CustomID(), ":")
	if len(parts) != 3 || parts[0] != "music" {
		return
	}
	m.mu.Lock()
	view := m.views[parts[1]]
	if view != nil {
		if view.message == 0 {
			view.message = e.Message.ID
		}
		m.refreshTimerLocked(view)
	}
	m.mu.Unlock()
	if view == nil {
		m.componentError(e, "These music controls have expired. Run /queue again.")
		return
	}
	state, ok := e.Client().Caches.VoiceState(guild, e.User().ID)
	if !ok || state.ChannelID == nil {
		m.componentError(e, ":x: You need to be in a voice channel to use this command.")
		return
	}
	run := m.currentRun()
	if run == nil || run.ctx.Err() != nil {
		m.componentError(e, ":x: The bot is not connected to a voice channel.")
		return
	}
	if *state.ChannelID != run.voiceChannel() {
		m.componentError(e, ":x: You must be in the same voice channel as the bot to use this command.")
		return
	}
	reply, cancel := context.WithTimeout(m.ctx, 2500*time.Millisecond)
	defer cancel()
	switch parts[2] {
	case "pause":
		if !run.togglePause() {
			m.componentError(e, "Nothing is currently playing.")
			return
		}
		embeds := []discord.Embed{m.queueSnapshot(nil)}
		components := musicQueueButtons(view.id, false)
		_ = e.UpdateMessage(discord.MessageUpdate{Embeds: &embeds, Components: &components}, rest.WithCtx(reply))
	case "shuffle":
		if !run.shuffle() {
			m.componentError(e, "The music queue is empty.")
			return
		}
		embeds := []discord.Embed{m.queueSnapshot(nil)}
		components := musicQueueButtons(view.id, false)
		_ = e.UpdateMessage(discord.MessageUpdate{Embeds: &embeds, Components: &components}, rest.WithCtx(reply))
	case "skip":
		current, _, _ := run.snapshot()
		if err := run.skip(1); err != "" {
			m.componentError(e, err)
			return
		}
		_ = e.CreateMessage(discord.MessageCreate{Content: ":track_next: Skipped."}, rest.WithCtx(reply))
		m.editView(view, current, false)
	case "stop":
		if !m.slot.stopIfCurrent(run.voiceChannel(), run.done) {
			m.componentError(e, ":x: The voice session ended. Try the command again.")
			return
		}
		if e.DeferCreateMessage(false, rest.WithCtx(reply)) != nil {
			return
		}
		select {
		case <-run.done:
		case <-m.ctx.Done():
			return
		}
		response, stop := context.WithTimeout(m.ctx, 3*time.Second)
		defer stop()
		text := ":stop_button: Stopped and disconnected."
		_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &text}, rest.WithCtx(response))
		m.removeView(view)
		m.editView(view, nil, true)
	}
}
func (m *musicPlayback) componentError(e *events.ComponentInteractionCreate, text string) {
	reply, cancel := context.WithTimeout(m.ctx, 2500*time.Millisecond)
	defer cancel()
	_ = e.CreateMessage(discord.MessageCreate{Content: text, Flags: discord.MessageFlagEphemeral}, rest.WithCtx(reply))
}
