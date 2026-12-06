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
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

const radioURL = "https://stream-uk1.radioparadise.com/mp3-128"
const radioName = "Radio Paradise"

func radioCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{
		Name: "radio", Description: "Listen to live radio.",
		Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionSubCommand{Name: "play", Description: "Play Radio Paradise in your voice channel."},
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

func (s *radioSession) handle(ctx context.Context, e *events.ApplicationCommandInteractionCreate, guild snowflake.ID, action *string, busy *sync.Mutex) {
	if ctx.Err() != nil || action == nil {
		return
	}
	client := e.Client()
	state, ok := client.Caches.VoiceState(guild, e.User().ID)
	if !ok || state.ChannelID == nil {
		voiceReply(ctx, e, "Join a voice channel first.")
		return
	}
	channel := *state.ChannelID
	switch *action {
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
	case "play":
	default:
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
			discord.MessageUpdate{Content: &msg}, rest.WithCtx(reply)); err != nil && ctx.Err() == nil {
			slog.Warn("Could not update the radio reply")
		}
	}

	started := false
	err = playRadio(listen, radioURL, func() (voice.Conn, error) {
		state, ok := client.Caches.VoiceState(guild, e.User().ID)
		if !ok || state.ChannelID == nil || *state.ChannelID != channel {
			return nil, errors.New("requester left the voice channel")
		}
		return client.VoiceManager.CreateConn(guild), nil
	}, channel, func() {
		started = true
		go update("Now playing: " + radioName + ". Use /radio stop to disconnect.")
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

func playRadio(ctx context.Context, streamURL string, connection func() (voice.Conn, error), channel snowflake.ID, started func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Limit both startup and an ongoing stall without putting a short total
	// timeout on the HTTP response, whose body is the continuous broadcast.
	watchdog := time.AfterFunc(20*time.Second, cancel)
	defer watchdog.Stop()

	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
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

	// Only the built-in station is fetched. FFmpeg never gets a network URL.
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error",
		"-protocol_whitelist", "pipe", "-f", "mp3", "-i", "pipe:0", "-map", "0:a:0", "-map_metadata", "-1",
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
