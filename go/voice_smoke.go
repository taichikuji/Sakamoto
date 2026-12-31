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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/godave/golibdave"
	"github.com/disgoorg/godave/libdave"
	"github.com/disgoorg/snowflake/v2"
)

const (
	voiceCommandName     = "sakamoto-go-voice"
	voiceStopCommandName = "sakamoto-go-voice-stop"
	maxTestAudioFrames   = 180 * 50
)

type voiceTestSession struct {
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	channel snowflake.ID
	done    chan struct{}
	closed  bool
}

func (s *voiceTestSession) begin(parent context.Context, channel snowflake.ID) (context.Context, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx != nil || parent.Err() != nil {
		return nil, false
	}
	s.ctx, s.cancel = context.WithCancel(parent)
	s.channel = channel
	s.done = make(chan struct{})
	return s.ctx, true
}

func (s *voiceTestSession) stop(channel snowflake.ID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || s.channel != channel {
		return false
	}
	s.cancel()
	return true
}

func (s *voiceTestSession) current() (snowflake.ID, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		return 0, nil
	}
	return s.channel, s.done
}

func (s *voiceTestSession) stopIfCurrent(channel snowflake.ID, done <-chan struct{}) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || s.channel != channel || s.done != done {
		return false
	}
	s.cancel()
	return true
}

func (s *voiceTestSession) moveIfCurrent(before, after snowflake.ID, done <-chan struct{}) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || s.ctx.Err() != nil || after == 0 || s.channel != before || s.done != done {
		return false
	}
	s.channel = after
	return true
}

func (s *voiceTestSession) cancelIfCurrent(done <-chan struct{}) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || s.done != done {
		return false
	}
	s.cancel()
	return true
}

func (s *voiceTestSession) end(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx != ctx {
		return
	}
	s.cancel()
	close(s.done)
	s.ctx, s.cancel, s.channel = nil, nil, 0
}

func (s *voiceTestSession) wait() {
	s.mu.Lock()
	s.closed = true
	done := s.done
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

// Delegate to real libdave and report the first non-passthrough frame, without logging keys or audio.
type observedDAVE struct {
	godave.Session
	once sync.Once
}

func (s *observedDAVE) Encrypt(ssrc uint32, frame, encrypted []byte) (int, error) {
	n, err := s.Session.Encrypt(ssrc, frame, encrypted)
	if err == nil && n > len(frame) {
		s.once.Do(func() {
			slog.Info("DAVE encrypted Opus frame", "provider", "golibdave", "plain_bytes", len(frame), "encrypted_bytes", n)
		})
	}
	return n, err
}

// Generated from a 660 Hz sine; 48 kHz stereo Opus, 20 ms per frame.
//
//go:embed test-tone.opusframes
var testTone []byte

func configureVoice(ctx context.Context, selectedGuild func() snowflake.ID, l *loader) ([]bot.ConfigOpt, func()) {
	sources := newMusicSources(ctx, "yt-dlp")
	players := &guildPlayers{ctx: ctx, sources: sources, players: make(map[snowflake.ID]*musicPlayback)}
	l.add("audio.music", musicCommands(), func(lifetime context.Context, x *extension) error {
		// Existing playback and requests belong to the shared engine. A new
		// generation owns its own cache and command entry points.
		sources.resetCache(lifetime)
		x.close = func() { sources.disableCache(lifetime) }
		x.listeners = []listener{
			listen(func(e *events.ApplicationCommandInteractionCreate) {
				guild := selectedGuild()
				data, ok := e.Data.(discord.SlashCommandInteractionData)
				if id := e.GuildID(); !ok || id == nil || !allowsGuild(guild, *id) || lifetime.Err() != nil {
					return
				}
				switch data.CommandName() {
				case "play", "stop", "queue", "skip":
					if music := players.get(*e.GuildID(), true); music != nil {
						handleMusic(ctx, e, *e.GuildID(), data, music)
					} else {
						voiceReply(ctx, e, ":x: The voice session ended. Try the command again.")
					}
				}
			}),
			listen(func(e *events.AutocompleteInteractionCreate) {
				guild := selectedGuild()
				if id := e.GuildID(); id != nil && allowsGuild(guild, *id) && lifetime.Err() == nil && e.Data.CommandName == "play" {
					sources.autocomplete(e, integrationHTTP, musicSuggestURL)
				}
			}),
		}
		return nil
	})
	l.add("audio.radio", []discord.SlashCommandCreate{radioCommand()}, func(lifetime context.Context, x *extension) error {
		x.listeners = []listener{
			listen(func(e *events.ApplicationCommandInteractionCreate) {
				guild := selectedGuild()
				data, ok := e.Data.(discord.SlashCommandInteractionData)
				if id := e.GuildID(); ok && id != nil && allowsGuild(guild, *id) && lifetime.Err() == nil && data.CommandName() == "radio" {
					if music := players.get(*id, true); music != nil {
						handleRadio(ctx, e, *id, data, music)
					} else {
						voiceReply(ctx, e, ":x: The voice session ended. Try the command again.")
					}
				}
			}),
			listen(func(e *events.AutocompleteInteractionCreate) {
				guild := selectedGuild()
				if id := e.GuildID(); id != nil && allowsGuild(guild, *id) && lifetime.Err() == nil && e.Data.CommandName == "radio" && e.Data.SubCommandName != nil && *e.Data.SubCommandName == "search" {
					if music := players.get(*id, true); music != nil {
						music.radioAutocomplete(e)
					}
				}
			}),
		}
		return nil
	})
	if developmentProbes {
		probe := func(e *events.ApplicationCommandInteractionCreate) {
			guildID := selectedGuild()
			data, ok := e.Data.(discord.SlashCommandInteractionData)
			if id := e.GuildID(); guildID == 0 || id == nil || *id != guildID || !ok || ctx.Err() != nil {
				return
			}
			music := players.get(guildID, true)
			if music == nil {
				return
			}
			session := music.slot
			switch data.CommandName() {
			case voiceStopCommandName:
				state, ok := e.Client().Caches.VoiceState(guildID, e.User().ID)
				if !ok || state.ChannelID == nil || !session.stop(*state.ChannelID) {
					voiceReply(ctx, e, "Join the active voice test's channel first.")
					return
				}
				voiceReply(ctx, e, "Stopping the voice test and disconnecting.")
				return
			case voiceCommandName:
			default:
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
			playCtx, accepted := session.begin(ctx, *state.ChannelID)
			if !accepted {
				voiceReply(ctx, e, "A voice test is already running.")
				return
			}
			// Voice.Open needs the gateway to process state updates while it waits.
			go func() {
				defer session.end(playCtx)

				ack, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
				err := e.DeferCreateMessage(true, rest.WithCtx(ack))
				cancel()
				if err != nil || ctx.Err() != nil {
					return
				}

				result := "Could not prepare the mounted test clip. Check the bot logs."
				prep, cancel := context.WithTimeout(playCtx, 15*time.Second)
				audio, name, err := loadMountedTestAudio(prep, "/test-audio")
				cancel()
				if err == nil {
					slog.Info("Voice test starting", "channel_id", *state.ChannelID, "active_players", 1)
					try, cancel := context.WithTimeout(playCtx, 210*time.Second)
					err = playTestAudio(try, client.VoiceManager.CreateConn(guildID), *state.ChannelID, audio)
					cancel()
					result = "Sent the " + name + " and requested disconnect."
					if err != nil {
						result = "Voice test failed. Check the bot logs and its Connect and Speak permissions."
					}
					if errors.Is(err, context.Canceled) {
						result = "Voice test stopped and disconnected."
					}
					slog.Info("Voice test finished", "connection_removed", client.VoiceManager.GetConn(guildID) == nil, "active_players", 0)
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

		l.add("development.voice", []discord.SlashCommandCreate{
			{Name: voiceCommandName, Description: "Play the mounted local test track in your voice channel."},
			{Name: voiceStopCommandName, Description: "Stop the local voice test and disconnect."},
		}, func(_ context.Context, x *extension) error { x.listeners = []listener{listen(probe)}; return nil })
	}
	return []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuilds, gateway.IntentGuildVoiceStates)),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagGuilds, cache.FlagChannels, cache.FlagVoiceStates)),
		bot.WithVoiceManagerConfigOpts(
			voice.WithDaveSessionCreateFunc(func(logger *slog.Logger, user godave.UserID, callbacks godave.Callbacks) godave.Session {
				return &observedDAVE{Session: golibdave.NewSession(logger, user, callbacks)}
			}),
			voice.WithConnConfigOpts(voice.WithConnEventHandlerFunc(func(_ voice.Gateway, op voice.Opcode, _ int, data voice.GatewayMessageData) {
				if d, ok := data.(voice.GatewayMessageDataSessionDescription); ok {
					slog.Info("Voice DAVE negotiated", "protocol_version", d.DaveProtocolVersion)
				}
				if op == voice.OpcodeResumed {
					slog.Info("Voice gateway resumed automatically")
				}
			})),
		),
		bot.WithEventListenerFunc(func(e *events.ComponentInteractionCreate) {
			guild := selectedGuild()
			if id := e.GuildID(); id == nil || !allowsGuild(guild, *id) || ctx.Err() != nil || !strings.HasPrefix(e.Data.CustomID(), "music:") {
				return
			}
			if music := players.get(*e.GuildID(), false); music != nil {
				music.work(func() { music.component(e, *e.GuildID()) })
			}
		}),
		bot.WithEventListenerFunc(func(e *events.GuildVoiceStateUpdate) {
			guild := e.VoiceState.GuildID
			if allowsGuild(selectedGuild(), guild) {
				if music := players.get(guild, false); music != nil {
					handleMusicVoiceState(ctx, e, guild, music.slot)
				}
			}
		}),
		bot.WithEventListenerFunc(func(e *events.GuildLeave) { players.leave(e.GuildID) }),
	}, players.close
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
	const maxBytes = maxTestAudioFrames * (1275 + 4)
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
		if count == maxTestAudioFrames {
			return errors.New("test clip is longer than three minutes")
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
	if err := openVoiceFrames(ctx, conn, channel); err != nil {
		return err
	}
	return sendVoiceFrames(ctx, conn, next, started, nil)
}

func openVoiceFrames(ctx context.Context, conn voice.Conn, channel snowflake.ID) error {
	join, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := conn.Open(join, channel, false, true); err != nil {
		return fmt.Errorf("join voice: %w", err)
	}
	ticks := time.NewTicker(20 * time.Millisecond)
	defer ticks.Stop()
	for !conn.DAVE().Ready() {
		select {
		case <-join.Done():
			return fmt.Errorf("wait for DAVE encryption: %w", join.Err())
		case <-ticks.C:
		}
	}
	return nil
}

func sendVoiceFrames(ctx context.Context, conn voice.Conn, next func() ([]byte, error), started func(), beforeFrame func(context.Context) error) error {
	speaking, cancel := context.WithTimeout(ctx, 3*time.Second)
	err := conn.SetSpeaking(speaking, voice.SpeakingFlagMicrophone)
	cancel()
	if err != nil {
		return fmt.Errorf("start speaking: %w", err)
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
	playbackStarted := time.Now()
	sent := 0
	send := func(frame []byte) error {
		if err := sendVoiceFrame(ctx, conn, frame, waitFrame, 30*time.Second); err != nil {
			return err
		}
		sent++
		if sent == 1 || sent%500 == 0 {
			slog.Info("Voice playback progress", "frames", sent, "elapsed", time.Since(playbackStarted).Round(time.Millisecond), "dave_ready", conn.DAVE().Ready())
		}
		return nil
	}
	for {
		if beforeFrame != nil {
			if err := beforeFrame(ctx); err != nil {
				return err
			}
		}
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

// Keep one frame/player while the existing connection recovers. Each attempt
// calls the SDK with plaintext Opus again, so its encryption nonce advances;
// encrypted packets are never replayed. A missing ratchet can occur between
// Ready and Encrypt during an epoch change; wait for keys without passthrough.
// All other encryption errors end playback.
func sendVoiceFrame(ctx context.Context, conn voice.Conn, frame []byte, wait func() error, recoveryTimeout time.Duration) error {
	var interrupted time.Time
	var lastError error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !interrupted.IsZero() && time.Since(interrupted) >= recoveryTimeout {
			if lastError == nil {
				lastError = errors.New("DAVE session did not become ready")
			}
			return fmt.Errorf("voice recovery timed out: %w", lastError)
		}
		if err := wait(); err != nil {
			return err
		}
		if !conn.DAVE().Ready() {
			if interrupted.IsZero() {
				interrupted = time.Now()
			}
			continue
		}
		_, err := conn.UDP().Write(frame)
		if err == nil {
			if !interrupted.IsZero() {
				slog.Info("Voice frame sending resumed", "interruption", time.Since(interrupted).Round(time.Millisecond), "active_players", 1)
			}
			return nil
		}
		missingRatchet := errors.Is(err, libdave.ErrMissingKeyRatchet)
		if !missingRatchet && !errors.Is(err, syscall.ENETUNREACH) && !errors.Is(err, syscall.EHOSTUNREACH) && !errors.Is(err, syscall.ENETDOWN) && !errors.Is(err, syscall.ETIMEDOUT) {
			return fmt.Errorf("write voice audio: %w", err)
		}
		lastError = err
		if interrupted.IsZero() {
			interrupted = time.Now()
			if missingRatchet {
				slog.Warn("Voice DAVE epoch interrupted; waiting for encryption keys", "recovery_limit", recoveryTimeout)
			} else {
				slog.Warn("Voice network interrupted; retaining the current frame and player", "recovery_limit", recoveryTimeout)
			}
		}
	}
}
