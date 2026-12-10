//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"path"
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
		{Name: "play", Description: "Play a direct HTTP(S) audio URL (migration preview).", Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionString{Name: "query", Description: "Direct audio URL. Search and provider pages are not ported yet.", Required: true},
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

func handleMusic(ctx context.Context, e *events.ApplicationCommandInteractionCreate, guild snowflake.ID, data discord.SlashCommandInteractionData, session *voiceTestSession) {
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
		privateError(":x: This preview accepts a direct HTTP(S) audio URL; search and provider pages are still pending.")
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
		started := false
		var announcementDone <-chan struct{}
		httpClient := streamHTTPClient()
		defer httpClient.CloseIdleConnections()
		err = playAudioURL(play, httpClient, u.String(), func() (voice.Conn, error) {
			state, ok := client.Caches.VoiceState(guild, e.User().ID)
			if play.Err() != nil {
				return nil, play.Err()
			}
			if !ok || state.ChannelID == nil || *state.ChannelID != channel {
				return nil, errors.New("requester changed voice channels")
			}
			return client.VoiceManager.CreateConn(guild), nil
		}, channel, func() {
			started = true
			title := path.Base(u.Path)
			if runes := []rune(title); len(runes) > 120 {
				title = string(runes[:120])
			}
			title = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "`", "\\`", "~", "\\~", "|", "\\|").Replace(title)
			if title == "." || title == "/" {
				title = "audio"
			}
			message := ":notes: Now playing: **" + title + "**"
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
			failure, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			_, _ = client.Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{Content: ":x: Failed to start or continue playback. Check the URL and voice permissions.", Flags: discord.MessageFlagEphemeral}, rest.WithCtx(failure))
		}
	}()
}
