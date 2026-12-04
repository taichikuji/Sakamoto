//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

func configureVoice(ctx context.Context, guildID snowflake.ID) (*discord.SlashCommandCreate, []bot.ConfigOpt, func()) {
	var busy sync.Mutex
	listen := func(e *events.ApplicationCommandInteractionCreate) {
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if id := e.GuildID(); id == nil || *id != guildID || !ok || data.CommandName() != voiceCommandName || ctx.Err() != nil {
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

			try, cancel := context.WithTimeout(ctx, 15*time.Second)
			err = playTestTone(try, client.VoiceManager.CreateConn(guildID), *state.ChannelID)
			cancel()
			if ctx.Err() != nil {
				return
			}
			result := "Sent the test tone and requested disconnect."
			if err != nil {
				slog.Warn("Voice test failed", "error", err)
				result = "Voice test failed. Check the bot logs and its Connect and Speak permissions."
			}
			update, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if _, err := client.Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(),
				discord.MessageUpdate{Content: &result}, rest.WithCtx(update)); err != nil {
				slog.Warn("Could not update the voice test reply")
			}
		}()
	}

	return &discord.SlashCommandCreate{Name: voiceCommandName, Description: "Play a short test tone in your voice channel."}, []bot.ConfigOpt{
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

func playTestTone(ctx context.Context, conn voice.Conn, channel snowflake.ID) error {
	defer func() {
		leave, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn.Close(leave)
	}()
	if err := conn.Open(ctx, channel, false, true); err != nil {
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
		if err := waitFrame(); err != nil {
			return fmt.Errorf("wait for DAVE encryption: %w", err)
		}
	}
	if err := conn.SetSpeaking(ctx, voice.SpeakingFlagMicrophone); err != nil {
		return fmt.Errorf("start speaking: %w", err)
	}
	ticks.Reset(20 * time.Millisecond)
	frames := voice.NewOpusReader(bytes.NewReader(testTone))
	defer frames.Close()
	send := func(frame []byte) error {
		if err := waitFrame(); err != nil {
			return err
		}
		if _, err := conn.UDP().Write(frame); err != nil {
			return fmt.Errorf("write test audio: %w", err)
		}
		return nil
	}
	for {
		frame, err := frames.ProvideOpusFrame()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read test tone: %w", err)
		}
		if err := send(frame); err != nil {
			return err
		}
	}
	for range 5 {
		if err := send(voice.SilenceAudioFrame); err != nil {
			return err
		}
	}
	return conn.SetSpeaking(ctx, 0)
}
