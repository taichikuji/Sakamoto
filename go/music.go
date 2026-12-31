//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

func musicCommands() []discord.SlashCommandCreate {
	return append([]discord.SlashCommandCreate{
		{Name: "play", Description: "Play a song or audio. Provide a search term or URL.", Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionString{Name: "query", Description: "YouTube search term or supported audio URL.", Required: true, Autocomplete: true},
		}},
		{Name: "stop", Description: "Stop the currently playing audio and disconnect."},
	}, musicQueueCommands()...)
}

func handleMusic(ctx context.Context, e *events.ApplicationCommandInteractionCreate, guild snowflake.ID, data discord.SlashCommandInteractionData, m *musicPlayback) {
	outcome := trackCommand(e)
	privateError := func(text string) { outcome.finish(false); voiceReply(ctx, e, text) }
	if data.CommandName() == "queue" {
		m.work(func() {
			defer outcome.finish(false)
			delivered, err := m.showQueue(e)
			outcome.finish(delivered && err == nil)
		})
		return
	}
	if data.CommandName() == "play" && strings.TrimSpace(data.String("query")) == "" {
		privateError(":x: You must provide a search term or URL.")
		return
	}
	client := e.Client()
	state, ok := client.Caches.VoiceState(guild, e.User().ID)
	if !ok || state.ChannelID == nil {
		privateError(":x: You need to be in a voice channel to use this command.")
		return
	}
	channel := *state.ChannelID
	if data.CommandName() == "stop" || data.CommandName() == "skip" {
		active, done := m.slot.current()
		if active == 0 {
			privateError(":x: The bot is not connected to a voice channel.")
			return
		}
		if active != channel {
			privateError(":x: You must be in the same voice channel as the bot to use this command.")
			return
		}
		if data.CommandName() == "skip" {
			run := m.currentRun()
			if run == nil {
				privateError(":x: Nothing is currently playing.")
				return
			}
			amount, exists := data.OptInt("amount")
			if !exists {
				amount = 1
			}
			if err := run.skip(amount); err != "" {
				privateError(err)
				return
			}
			text := ":track_next: Skipped."
			if amount != 1 {
				text = fmt.Sprintf(":track_next: Skipped %d songs.", amount)
			}
			reply, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			defer cancel()
			outcome.finish(e.CreateMessage(discord.MessageCreate{Content: text}, rest.WithCtx(reply)) == nil)
			return
		}
		if !m.slot.stopIfCurrent(channel, done) {
			privateError(":x: The voice session ended. Try the command again.")
			return
		}
		m.work(func() {
			defer outcome.finish(false)
			ack, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			err := e.DeferCreateMessage(false, rest.WithCtx(ack))
			cancel()
			if err != nil {
				return
			}
			select {
			case <-done:
				outcome.finish(updateMusicReply(ctx, e, ":stop_button: Stopped and disconnected.") == nil)
			case <-ctx.Done():
			}
		})
		return
	}
	run, problem := m.reserveInteraction(e, guild, channel)
	if problem != "" {
		privateError(problem)
		return
	}
	if !m.work(func() {
		defer outcome.finish(false)
		defer run.finishRequest()
		ack, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		err := e.DeferCreateMessage(false, rest.WithCtx(ack))
		cancel()
		if err != nil {
			return
		}
		run.activate()
		query := strings.TrimSpace(data.String("query"))
		info, err := m.sources.resolve(run.ctx, query)
		select {
		case <-run.ready:
		case <-ctx.Done():
			return
		}
		if run.connectErr != nil && !errors.Is(run.connectErr, context.Canceled) {
			_ = updateMusicReply(ctx, e, ":x: Failed to connect to the voice channel. Error: could not establish voice connection.")
			return
		}
		if run.ctx.Err() != nil {
			_ = updateMusicReply(ctx, e, audioRequestEnded(e, guild, channel))
			return
		}
		now, present := client.Caches.VoiceState(guild, e.User().ID)
		if !present || now.ChannelID == nil || *now.ChannelID != channel {
			_ = updateMusicReply(ctx, e, ":x: You changed voice channels. Try the command again.")
			return
		}
		if run.voiceChannel() != channel {
			_ = updateMusicReply(ctx, e, ":x: I am already playing in another voice channel.")
			return
		}
		if err != nil {
			slog.Warn("Audio source resolution failed", "error", err)
			_ = updateMusicReply(ctx, e, ":x: Failed to retrieve audio.")
			return
		}
		announce := musicAnnouncer(client, e.Channel().ID())

		if _, urlErr := directAudioURL(query); urlErr == nil && (info.Type == "playlist" || info.Type == "multi_video") {
			start, count, problem := run.enqueuePlaylist(musicPlaylistEntries(info), announce)
			if problem != "" {
				_ = updateMusicReply(ctx, e, problem)
				return
			}
			if start == nil {
				outcome.finish(updateMusicReply(ctx, e, fmt.Sprintf(":ballot_box_with_check: Added **%d** tracks from the playlist to the queue.", count)) == nil)
				return
			}
			select {
			case result := <-start.result:
				if result.track == nil {
					_ = updateMusicReply(ctx, e, ":x: Failed to start playlist playback.")
					return
				}
				outcome.finish(updateMusicReply(ctx, e, musicPlaylistStarted(result.track, result.queued)) == nil)
			case <-run.ctx.Done():
				_ = updateMusicReply(ctx, e, audioRequestEnded(e, guild, channel))
			}
			return
		}
		metadata, err := info.first()
		if err != nil {
			_ = updateMusicReply(ctx, e, ":x: Failed to retrieve audio.")
			return
		}
		if _, err := directAudioURL(metadata.URL); err != nil {
			_ = updateMusicReply(ctx, e, ":x: Failed to retrieve audio.")
			return
		}
		track := &musicTrack{Source: metadata.sourceURL(query), Title: metadata.title(), Duration: metadata.duration(), stream: metadata.URL, copyOpus: metadata.copyOpus()}
		queued, problem := run.enqueue(track, announce)
		if problem != "" {
			_ = updateMusicReply(ctx, e, problem)
			return
		}
		if queued {
			outcome.finish(updateMusicReply(ctx, e, ":ballot_box_with_check: Added to queue: **"+escapeMarkdown(track.Title)+"** ["+track.Duration+"]") == nil)
			return
		}
		select {
		case started := <-track.started:
			if !started {
				_ = updateMusicReply(ctx, e, ":x: Failed to start playback.")
				return
			}
			outcome.finish(updateMusicReply(ctx, e, musicNowPlayingText(track)) == nil)
		case <-run.ctx.Done():
			_ = updateMusicReply(ctx, e, audioRequestEnded(e, guild, channel))
		}
	}) {
		run.finishRequest()
		outcome.finish(false)
	}
}

func updateMusicReply(ctx context.Context, e *events.ApplicationCommandInteractionCreate, text string) error {
	reply, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &text, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(reply))
	return err
}

func audioRequestEnded(e *events.ApplicationCommandInteractionCreate, guild, channel snowflake.ID) string {
	state, present := e.Client().Caches.VoiceState(guild, e.User().ID)
	if !present || state.ChannelID == nil || *state.ChannelID != channel {
		return ":x: You changed voice channels. Try the command again."
	}
	return ":x: The voice session ended. Try the command again."
}
func musicTrackAnnouncement(track *musicTrack) string {
	if track.Duration == "LIVE" {
		return ":radio: Playing **" + escapeMarkdown(track.Title) + "** on Radio Garden"
	}
	return musicNowPlayingText(track)
}
func musicNowPlayingText(track *musicTrack) string {
	return ":notes: Now playing: **" + escapeMarkdown(track.Title) + "** [" + track.Duration + "]"
}
func musicNowPlaying(track *musicMetadata) string {
	return musicNowPlayingText(&musicTrack{Title: track.title(), Duration: track.duration()})
}

func handleMusicVoiceState(ctx context.Context, e *events.GuildVoiceStateUpdate, guild snowflake.ID, session *voiceTestSession) {
	if guild == 0 || e.VoiceState.GuildID != guild || ctx.Err() != nil {
		return
	}
	channel, done := session.current()
	if channel == 0 || voiceChannelID(e.OldVoiceState) != channel || voiceChannelID(e.VoiceState) == channel {
		return
	}
	if e.VoiceState.UserID == e.Client().ID() {
		// Dispatch may overlap a later gateway event. Trust the fresh cache,
		// not an obsolete move/disconnect, before changing session ownership.
		latest, _ := e.Client().Caches.VoiceState(guild, e.Client().ID())
		if voiceChannelID(latest) != voiceChannelID(e.VoiceState) {
			return
		}
		after := voiceChannelID(e.VoiceState)
		if after == 0 {
			session.stopIfCurrent(channel, done)
			return
		}
		if !session.moveIfCurrent(channel, after, done) {
			return
		}
		channel = after
	}
	for state := range e.Client().Caches.VoiceStates(guild) {
		if voiceChannelID(state) == channel && state.UserID != e.Client().ID() {
			return
		}
	}
	session.stopIfCurrent(channel, done)
}

func (m *musicPlayback) reserveInteraction(e *events.ApplicationCommandInteractionCreate, guild, channel snowflake.ID) (*musicRun, string) {
	if e.Channel().ID() == 0 {
		return nil, ":x: This command must be used in a text channel."
	}
	value, cached := e.Client().Caches.Channel(channel)
	target, ok := value.(discord.GuildChannel)
	if !cached || !ok || target.GuildID() != guild || (target.Type() != discord.ChannelTypeGuildVoice && target.Type() != discord.ChannelTypeGuildStageVoice) {
		return nil, ":x: You need to be in a voice channel to use this command."
	}
	return m.reserve(guild, channel, func() voice.Conn { return m.newConn(e.Client(), guild) })
}
func musicAnnouncer(client *bot.Client, channel snowflake.ID) func(context.Context, *musicTrack) {
	return func(play context.Context, track *musicTrack) {
		send, cancel := context.WithTimeout(play, 3*time.Second)
		defer cancel()
		_, err := client.Rest.CreateMessage(channel, discord.MessageCreate{Content: musicTrackAnnouncement(track), AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(send))
		if err != nil && play.Err() == nil {
			slog.Warn("Could not announce the next audio track")
		}
	}
}
