//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func radioCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{Name: "radio", Description: "Play radio stations.", Options: []discord.ApplicationCommandOption{
		discord.ApplicationCommandOptionSubCommand{Name: "search", Description: "Play a radio station by search, URL, or channel ID.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{Name: "query", Description: "A station query, radio URL, or channel ID.", Required: true, Autocomplete: true}}},
		discord.ApplicationCommandOptionSubCommand{Name: "balloon", Description: "Play a random radio station."},
	}}
}

func handleRadio(ctx context.Context, e *events.ApplicationCommandInteractionCreate, guild snowflake.ID, data discord.SlashCommandInteractionData, m *musicPlayback) {
	outcome := trackCommand(e)
	privateError := func(text string) { outcome.finish(false); voiceReply(ctx, e, text) }
	var query *string
	if data.SubCommandName == nil {
		return
	}
	switch *data.SubCommandName {
	case "search":
		value := data.String("query")
		if strings.TrimSpace(value) == "" {
			privateError(":x: You must provide a station query, URL, or channel ID.")
			return
		}
		query = &value
	case "balloon":
	default:
		return
	}
	state, ok := e.Client().Caches.VoiceState(guild, e.User().ID)
	if !ok || state.ChannelID == nil {
		privateError(":x: You need to be in a voice channel to use this command.")
		return
	}
	channel := *state.ChannelID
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
		lookup, stop := context.WithTimeout(run.ctx, 45*time.Second)
		station, err := m.garden.resolve(lookup, query)
		stream := ""
		if err == nil {
			stream, err = m.garden.resolveStream(lookup, station.ID)
		}
		stop()
		if run.ctx.Err() != nil {
			_ = updateMusicReply(ctx, e, audioRequestEnded(e, guild, channel))
			return
		}
		if err != nil {
			var input gardenInputError
			message := ":x: Failed to reach radio source. Try again later."
			if errors.As(err, &input) {
				message = ":x: " + input.Error()
			} else {
				slog.Warn("Radio Garden resolution failed", "error", err)
			}
			_ = updateMusicReply(ctx, e, message)
			return
		}
		current, present := e.Client().Caches.VoiceState(guild, e.User().ID)
		if !present || current.ChannelID == nil || *current.ChannelID != channel {
			_ = updateMusicReply(ctx, e, ":x: You changed voice channels. Try the command again.")
			return
		}
		run.activate()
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
		current, present = e.Client().Caches.VoiceState(guild, e.User().ID)
		if !present || current.ChannelID == nil || *current.ChannelID != channel {
			_ = updateMusicReply(ctx, e, ":x: You changed voice channels. Try the command again.")
			return
		}
		track := &musicTrack{Source: m.garden.streamURL(station.ID), Title: station.Title, Duration: "LIVE", stream: stream}
		if run.voiceChannel() != channel {
			_ = updateMusicReply(ctx, e, ":x: I am already playing in another voice channel.")
			return
		}
		queued, problem := run.enqueue(track, musicAnnouncer(e.Client(), e.Channel().ID()))
		if problem != "" {
			_ = updateMusicReply(ctx, e, problem)
			return
		}
		title := escapeMarkdown(station.Title)
		if queued {
			outcome.finish(updateMusicReply(ctx, e, ":ballot_box_with_check: Added to queue: :radio: **"+title+"** [LIVE]") == nil)
			return
		}
		select {
		case started := <-track.started:
			if !started {
				_ = updateMusicReply(ctx, e, ":x: Failed to start playback.")
				return
			}
			outcome.finish(updateMusicReply(ctx, e, ":radio: Now playing: **"+title+"** using radio source") == nil)
		case <-run.ctx.Done():
			_ = updateMusicReply(ctx, e, audioRequestEnded(e, guild, channel))
		}
	}) {
		run.finishRequest()
		outcome.finish(false)
	}
}

func (m *musicPlayback) radioAutocomplete(e *events.AutocompleteInteractionCreate) {
	m.work(func() {
		work, cancel := context.WithTimeout(m.ctx, 2*time.Second)
		choices, _ := m.garden.suggestions(work, e.Data.String("query"))
		cancel()
		reply, stop := context.WithTimeout(m.ctx, 500*time.Millisecond)
		defer stop()
		_ = e.AutocompleteResult(choices, rest.WithCtx(reply))
	})
}
