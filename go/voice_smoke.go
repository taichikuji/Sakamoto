//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave/golibdave"
	"github.com/disgoorg/snowflake/v2"
)

const voiceCommandName = "sakamoto-go-voice"

// Generated from a 660 Hz sine; 48 kHz stereo Opus, 20 ms per frame.
//
//go:embed test-tone.opusframes
var testTone []byte

func configureVoice(ctx context.Context, testGuild func() snowflake.ID) ([]discord.SlashCommandCreate, []bot.ConfigOpt, func()) {
	var busy sync.Mutex
	var radio radioSession
	listen := func(e *events.ApplicationCommandInteractionCreate) {
		guildID := testGuild()
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if id := e.GuildID(); guildID == 0 || id == nil || *id != guildID || !ok || ctx.Err() != nil {
			return
		}
		switch data.CommandName() {
		case "radio":
			go radio.handle(ctx, e, guildID, data.SubCommandName, &busy)
			return
		case voiceCommandName:
		default:
			return
		}
		// Voice.Open needs the gateway to process state updates while it waits.
		go func() {
			if !busy.TryLock() {
				voiceReply(ctx, e, "A voice test is already running.")
				return
			}
			defer busy.Unlock()
			if ctx.Err() != nil {
				return
			}
			client := e.Client()
			state, ok := client.Caches.VoiceState(guildID, e.User().ID)
			if !ok || state.ChannelID == nil {
				voiceReply(ctx, e, "Join a voice channel first.")
				return
			}
			channel, ok := client.Caches.Channel(*state.ChannelID)
			if !ok || channel.Type() != discord.ChannelTypeGuildVoice {
				voiceReply(ctx, e, "Join a regular voice channel, not a Stage.")
				return
			}

			ack, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			err := e.DeferCreateMessage(true, rest.WithCtx(ack))
			cancel()
			if err != nil || ctx.Err() != nil {
				return
			}

			result := "Could not prepare the mounted test clip. Check the bot logs."
			prep, cancel := context.WithTimeout(ctx, 5*time.Second)
			audio, name, err := loadMountedTestAudio(prep, "/test-audio")
			cancel()
			if err == nil {
				try, cancel := context.WithTimeout(ctx, 20*time.Second)
				err = playTestAudio(try, client.VoiceManager.CreateConn(guildID), *state.ChannelID, audio)
				cancel()
				result = "Sent the " + name + " and requested disconnect."
				if err != nil {
					result = "Voice test failed. Check the bot logs and its Connect and Speak permissions."
				}
			}
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Warn("Voice test failed", "error", err)
			}
			update, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if _, err := client.Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(),
				discord.MessageUpdate{Content: &result}, rest.WithCtx(update)); err != nil {
				slog.Warn("Could not update the voice test reply")
			}
		}()
	}

	return []discord.SlashCommandCreate{
		{Name: voiceCommandName, Description: "Play a short test clip or tone in your voice channel."},
		radioCommand(),
	}, []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuilds, gateway.IntentGuildVoiceStates)),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagGuilds, cache.FlagChannels, cache.FlagVoiceStates)),
		bot.WithVoiceManagerConfigOpts(voice.WithDaveSessionCreateFunc(golibdave.NewSession)),
		bot.WithEventListenerFunc(listen),
	}, func() {
		busy.Lock()
		busy.Unlock()
	}
}

func voiceReply(ctx context.Context, e *events.ApplicationCommandInteractionCreate, content string) {
	replyCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	if err := e.CreateMessage(discord.MessageCreate{Content: content, Flags: discord.MessageFlagEphemeral}, rest.WithCtx(replyCtx)); err != nil {
		slog.Warn("Could not reply to the voice test command")
	}
}

func loadMountedTestAudio(ctx context.Context, base string) ([]byte, string, error) {
	audio, err := loadTestWAV(ctx, base+".wav")
	if errors.Is(err, os.ErrNotExist) {
		return loadTestAudio(base + ".opusframes")
	}
	return audio, "mounted WAV test clip", err
}

func loadTestAudio(path string) ([]byte, string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return testTone, "built-in beep", nil
	}
	if err != nil {
		return nil, "", err
	}
	const maxBytes = 250 * (1275 + 4)
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, "", errors.New("test clip is not a small regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	audio, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if err := validateTestAudio(audio); err != nil {
		return nil, "", err
	}
	return audio, "mounted test clip", nil
}

// Validate before DisGo reads frames: its length-prefixed reader assumes trusted input.
func validateTestAudio(audio []byte) error {
	if len(audio) == 0 {
		return errors.New("test clip is empty")
	}
	for count := 0; len(audio) > 0; count++ {
		if count == 250 {
			return errors.New("test clip is longer than five seconds")
		}
		if len(audio) < 4 {
			return errors.New("truncated test clip frame header")
		}
		size := binary.LittleEndian.Uint32(audio[:4])
		audio = audio[4:]
		if size < 2 || size > 1275 || int(size) > len(audio) {
			return errors.New("invalid test clip frame length")
		}
		if !isOpus20ms(audio[:size]) {
			return errors.New("test clip must use single 20 ms Opus frames")
		}
		audio = audio[size:]
	}
	return nil
}

func isOpus20ms(packet []byte) bool {
	if len(packet) < 2 || len(packet) > 1275 || packet[0]&3 != 0 {
		return false
	}
	config := packet[0] >> 3
	return (config < 12 && config%4 == 1) ||
		(config >= 12 && config < 16 && config%2 == 1) ||
		(config >= 16 && config%4 == 3)
}

func playTestAudio(ctx context.Context, conn voice.Conn, channel snowflake.ID, audio []byte) error {
	frames := voice.NewOpusReader(bytes.NewReader(audio))
	defer frames.Close()
	return playVoiceFrames(ctx, conn, channel, frames.ProvideOpusFrame, nil)
}

func playVoiceFrames(ctx context.Context, conn voice.Conn, channel snowflake.ID, next func() ([]byte, error), started func()) error {
	defer func() {
		leave, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn.Close(leave)
	}()
	join, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := conn.Open(join, channel, false, true); err != nil {
		return fmt.Errorf("join voice: %w", err)
	}
	ticks := time.NewTicker(20 * time.Millisecond)
	defer ticks.Stop()
	waitFrame := func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticks.C:
			return nil
		}
	}
	for !conn.DAVE().Ready() {
		select {
		case <-join.Done():
			return fmt.Errorf("wait for DAVE encryption: %w", join.Err())
		case <-ticks.C:
		}
	}
	if err := conn.SetSpeaking(join, voice.SpeakingFlagMicrophone); err != nil {
		return fmt.Errorf("start speaking: %w", err)
	}
	cancel()
	ticks.Reset(20 * time.Millisecond)
	send := func(frame []byte) error {
		if err := waitFrame(); err != nil {
			return err
		}
		if _, err := conn.UDP().Write(frame); err != nil {
			return fmt.Errorf("write voice audio: %w", err)
		}
		return nil
	}
	for {
		frame, err := next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read voice audio: %w", err)
		}
		if err := send(frame); err != nil {
			return err
		}
		if started != nil {
			started()
			started = nil
		}
	}
	for range 5 {
		if err := send(voice.SilenceAudioFrame); err != nil {
			return err
		}
	}
	return conn.SetSpeaking(ctx, 0)
}
