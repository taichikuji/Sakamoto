//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

const radioURL = "https://stream-uk1.radioparadise.com/mp3-128"

func radioCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{
		Name: "radio", Description: "Listen to live radio.",
		Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionSubCommand{Name: "search", Description: "Search Radio Garden and play the first matching station.", Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "query", Description: "Station name to search for.", Required: true},
			}},
			discord.ApplicationCommandOptionSubCommand{Name: "stop", Description: "Stop the radio in your voice channel."},
		},
	}
}

// The Go preview only registers commands in one test guild, so one slot suffices.
type radioSession struct {
	sync.Mutex
	channel snowflake.ID
	cancel  context.CancelFunc
}

func (s *radioSession) handle(ctx context.Context, e *events.ApplicationCommandInteractionCreate, guild snowflake.ID, data discord.SlashCommandInteractionData, busy *sync.Mutex) {
	if ctx.Err() != nil || data.SubCommandName == nil {
		return
	}
	client := e.Client()
	state, ok := client.Caches.VoiceState(guild, e.User().ID)
	if !ok || state.ChannelID == nil {
		voiceReply(ctx, e, "Join a voice channel first.")
		return
	}
	channel := *state.ChannelID
	switch *data.SubCommandName {
	case "stop":
		s.Lock()
		msg := "No radio is playing in your voice channel."
		if s.channel == channel && s.cancel != nil {
			s.cancel()
			msg = "Stopping the radio."
		}
		s.Unlock()
		voiceReply(ctx, e, msg)
		return
	case "search":
	default:
		return
	}
	query := strings.TrimSpace(data.String("query"))
	if len([]rune(query)) < 2 || len([]rune(query)) > 100 {
		voiceReply(ctx, e, "Enter a station name between 2 and 100 characters.")
		return
	}
	c, ok := client.Caches.Channel(channel)
	if !ok || c.Type() != discord.ChannelTypeGuildVoice {
		voiceReply(ctx, e, "Join a regular voice channel, not a Stage.")
		return
	}
	if !busy.TryLock() {
		voiceReply(ctx, e, "Audio is already running. Stop the radio in its voice channel first.")
		return
	}
	defer busy.Unlock()
	if ctx.Err() != nil {
		return
	}

	listen, stop := context.WithTimeout(ctx, 2*time.Hour)
	s.Lock()
	s.channel, s.cancel = channel, stop
	s.Unlock()
	defer func() {
		stop()
		s.Lock()
		s.channel, s.cancel = 0, nil
		s.Unlock()
	}()

	ack, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	err := e.DeferCreateMessage(true, rest.WithCtx(ack))
	cancel()
	if err != nil {
		return
	}
	update := func(msg string) {
		reply, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if _, err := client.Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(),
			discord.MessageUpdate{Content: &msg, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(reply)); err != nil && ctx.Err() == nil {
			slog.Warn("Could not update the radio reply")
		}
	}

	title, stream, err := searchRadioGarden(listen, gardenSearchClient, radioGardenAPI, query)
	if err != nil {
		switch {
		case listen.Err() != nil:
			update("Radio start cancelled.")
		case errors.Is(err, errStationNotFound):
			update("No Radio Garden station found. Try a more specific name.")
		default:
			slog.Warn("Radio Garden search failed", "error", err)
			update("Could not search Radio Garden. Try again later.")
		}
		return
	}
	title = strings.Join(strings.Fields(title), " ")
	if chars := []rune(title); len(chars) > 120 {
		title = string(chars[:120])
	}
	title = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "`", "\\`", "~", "\\~", "<", "\\<", ">", "\\>", "|", "\\|").Replace(title)
	streamClient := gardenStreamClient()
	defer streamClient.CloseIdleConnections()
	started := false
	err = playRadio(listen, streamClient, stream, func() (voice.Conn, error) {
		state, ok := client.Caches.VoiceState(guild, e.User().ID)
		if !ok || state.ChannelID == nil || *state.ChannelID != channel {
			return nil, errors.New("requester left the voice channel")
		}
		return client.VoiceManager.CreateConn(guild), nil
	}, channel, func() {
		started = true
		go update("Now playing: " + title + ". Use /radio stop to disconnect.")
	})
	if err != nil && listen.Err() == nil {
		slog.Warn("Radio playback ended", "error", err)
	}
	if !started && ctx.Err() == nil {
		msg := "Could not start the radio. Check the station and the bot's Connect and Speak permissions."
		if listen.Err() != nil {
			msg = "Radio start cancelled."
		}
		update(msg)
	}
}

func playRadio(ctx context.Context, client *http.Client, streamURL string, connection func() (voice.Conn, error), channel snowflake.ID, started func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Limit both startup and an ongoing stall without putting a short total
	// timeout on the HTTP response, whose body is the continuous broadcast.
	watchdog := time.AfterFunc(20*time.Second, cancel)
	defer watchdog.Stop()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("radio stream returned HTTP %d", res.StatusCode)
	}

	// FFmpeg decodes audio bytes only; it never receives a network URL.
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error",
		"-protocol_whitelist", "pipe", "-format_whitelist", "mp3,aac,ogg,flac,wav", "-i", "pipe:0", "-map", "0:a:0", "-map_metadata", "-1",
		"-ac", "2", "-ar", "48000", "-c:a", "libopus", "-frame_duration", "20",
		"-page_duration", "100000", "-f", "ogg", "pipe:1")
	cmd.Stdin = res.Body
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		cancel()
		res.Body.Close()
		cmd.Wait()
	}()

	frames := oggOpus{src: out}
	first, err := frames.next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("radio stream produced no audio")
		}
		return err
	}
	watchdog.Reset(25 * time.Second) // Let Discord complete its voice/DAVE handshake.
	conn, err := connection()
	if err != nil {
		return err
	}
	return playVoiceFrames(ctx, conn, channel, func() ([]byte, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		watchdog.Reset(15 * time.Second)
		if first != nil {
			frame := first
			first = nil
			return frame, nil
		}
		return frames.next()
	}, started)
}
