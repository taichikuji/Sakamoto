//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

func musicCommands() []discord.SlashCommandCreate {
	return []discord.SlashCommandCreate{
		{Name: "play", Description: "Play an audio URL (migration preview; queue and search pending).", Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionString{Name: "query", Description: "Audio or provider URL. Search and playlists are still pending.", Required: true},
		}},
		{Name: "stop", Description: "Stop the currently playing audio and disconnect."},
	}
}

func directAudioURL(query string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(query))
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("provide a direct HTTP(S) audio URL")
	}
	return u, nil
}

func handleMusic(ctx context.Context, e *events.ApplicationCommandInteractionCreate, guild snowflake.ID, data discord.SlashCommandInteractionData, session *voiceTestSession, sources *musicSources) {
	outcome := trackCommand(e)
	privateError := func(message string) { outcome.finish(false); voiceReply(ctx, e, message) }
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
	if data.CommandName() == "stop" {
		active, done := session.current()
		if active == 0 {
			privateError(":x: The bot is not connected to a voice channel.")
			return
		}
		if active != channel {
			privateError(":x: You must be in the same voice channel as the bot to use this command.")
			return
		}
		if !session.stopIfCurrent(channel, done) {
			privateError(":x: The voice session ended. Try the command again.")
			return
		}
		go func() {
			defer outcome.finish(false)
			ack, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			err := e.DeferCreateMessage(false, rest.WithCtx(ack))
			cancel()
			if err != nil {
				return
			}
			select {
			case <-done:
				message := ":stop_button: Stopped and disconnected."
				_, err := client.Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message}, rest.WithCtx(ctx))
				outcome.finish(err == nil)
			case <-ctx.Done():
			}
		}()
		return
	}
	u, err := directAudioURL(data.String("query"))
	if err != nil {
		privateError(":x: This preview accepts an HTTP(S) audio or provider URL; search is still pending.")
		return
	}
	c, ok := client.Caches.Channel(channel)
	if !ok || c.Type() != discord.ChannelTypeGuildVoice {
		privateError(":x: Join a regular voice channel. Stage playback is still pending.")
		return
	}
	play, accepted := session.begin(ctx, channel)
	if !accepted {
		active, _ := session.current()
		message := ":x: Audio is already running. Queuing is still pending; use /stop first."
		if active != channel {
			message = ":x: I am already playing in another voice channel."
		}
		privateError(message)
		return
	}
	go func() {
		defer outcome.finish(false)
		defer session.end(play)
		ack, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		err := e.DeferCreateMessage(false, rest.WithCtx(ack))
		cancel()
		if err != nil {
			return
		}
		update := func(message string) error {
			reply, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			_, err := client.Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(reply))
			return err
		}
		info, err := sources.resolve(play, u.String())
		if play.Err() != nil {
			_ = update(":x: The voice session ended. Try the command again.")
			return
		}
		if err != nil {
			slog.Warn("Audio source resolution failed", "error", err)
			_ = update(":x: Failed to retrieve audio.")
			return
		}
		if info.Type == "playlist" || info.Type == "multi_video" {
			_ = update(":x: Playlist playback is still pending in this test build.")
			return
		}
		track, err := info.first()
		if err != nil {
			_ = update(":x: Failed to retrieve audio.")
			return
		}
		if _, err = directAudioURL(track.URL); err != nil {
			_ = update(":x: Failed to retrieve audio.")
			return
		}
		stateNow, present := client.Caches.VoiceState(guild, e.User().ID)
		if !present || stateNow.ChannelID == nil || *stateNow.ChannelID != channel {
			_ = update(":x: You changed voice channels. Try the command again.")
			return
		}
		started := false
		var announcementDone <-chan struct{}
		httpClient := streamHTTPClient()
		defer httpClient.CloseIdleConnections()
		err = playResolvedAudioURL(play, httpClient, track.URL, track.copyOpus(), func() (voice.Conn, error) {
			state, ok := client.Caches.VoiceState(guild, e.User().ID)
			if play.Err() != nil {
				return nil, play.Err()
			}
			if !ok || state.ChannelID == nil || *state.ChannelID != channel {
				return nil, errMusicChannelChanged
			}
			return client.VoiceManager.CreateConn(guild), nil
		}, channel, func() {
			started = true
			message := musicNowPlaying(track)
			done := make(chan struct{})
			announcementDone = done
			go func() {
				defer close(done)
				update, cancel := context.WithTimeout(play, 3*time.Second)
				defer cancel()
				_, err := client.Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(update))
				outcome.finish(err == nil)
			}()
		})
		if announcementDone != nil {
			<-announcementDone
		}
		if err != nil && play.Err() == nil {
			slog.Warn("Direct audio playback failed", "started", started)
			// Python logs a failure after playback starts; it does not replace
			// the original announcement with an invented continuation error.
			if started {
				return
			}
			failure, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			message := ":x: Failed to start playback."
			if errors.Is(err, errMusicChannelChanged) {
				message = ":x: You changed voice channels. Try the command again."
			}
			_, _ = client.Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message}, rest.WithCtx(failure))
		}
	}()
}

var errMusicChannelChanged = errors.New("requester changed voice channels")

func musicNowPlaying(track *musicMetadata) string {
	return ":notes: Now playing: **" + escapeMarkdown(track.title()) + "** [" + track.duration() + "]"
}

func handleMusicVoiceState(ctx context.Context, e *events.GuildVoiceStateUpdate, guild snowflake.ID, session *voiceTestSession) {
	if guild == 0 || e.VoiceState.GuildID != guild || ctx.Err() != nil {
		return
	}
	channel, done := session.current()
	if channel == 0 || voiceChannelID(e.OldVoiceState) != channel || voiceChannelID(e.VoiceState) == channel {
		return
	}
	// Fresh cache state wins over a delayed leave callback. Other bots count
	// as members too, matching Python's empty-channel behavior.
	for state := range e.Client().Caches.VoiceStates(guild) {
		if voiceChannelID(state) == channel && state.UserID != e.Client().ID() {
			return
		}
	}
	session.stopIfCurrent(channel, done)
}
