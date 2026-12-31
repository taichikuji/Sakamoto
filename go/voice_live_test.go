//go:build voicesmoke && daveprobe

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/godave/golibdave"
	"github.com/disgoorg/snowflake/v2"
)

// Opt-in integration probe. Ordinary/native test runs never read credentials
// or contact Discord. It registers no commands and opens no application data.
func TestLiveLocalTrack(t *testing.T) {
	if os.Getenv("SAKAMOTO_GO_LIVE_VOICE") != "1" {
		t.Skip("explicit development Discord voice probe only")
	}
	guild, err := snowflake.Parse(os.Getenv("SAKAMOTO_GO_GUILD_ID"))
	if err != nil || guild == 0 {
		t.Fatal("set SAKAMOTO_GO_GUILD_ID to the development guild")
	}
	channel, err := snowflake.Parse(os.Getenv("SAKAMOTO_GO_LIVE_VOICE_CHANNEL"))
	if err != nil || channel == 0 {
		t.Fatal("set SAKAMOTO_GO_LIVE_VOICE_CHANNEL to a regular test voice channel")
	}
	token, err := os.ReadFile("/run/secrets/dev_token")
	if err != nil || strings.TrimSpace(string(token)) == "" {
		t.Fatal("mount the separate development token as /run/secrets/dev_token")
	}
	interrupt, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(interrupt, 6*time.Minute)
	defer cancel()
	audio, _, err := loadMountedTestAudio(ctx, "/test-audio")
	if err != nil || bytes.Equal(audio, testTone) {
		t.Fatal("mount a real local musical track; no tone fallback is allowed")
	}
	l := &loader{ctx: ctx}
	defer l.close()
	opts, wait := configureVoice(ctx, func() snowflake.ID { return guild }, l)
	ready := make(chan struct{}, 1)
	var encrypted atomic.Int64
	opts = append(opts,
		bot.WithEventListenerFunc(func(*events.GuildsReady) {
			select {
			case ready <- struct{}{}:
			default:
			}
		}),
		bot.WithVoiceManagerConfigOpts(voice.WithDaveSessionCreateFunc(func(logger *slog.Logger, user godave.UserID, callbacks godave.Callbacks) godave.Session {
			return &liveDAVE{Session: &observedDAVE{Session: golibdave.NewSession(logger, user, callbacks)}, encrypted: &encrypted}
		})),
	)
	client, err := disgo.New(strings.TrimSpace(string(token)), opts...)
	if err != nil {
		t.Fatal("could not initialize development client")
	}
	t.Cleanup(func() {
		cancel()
		wait()
		closeCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		client.Close(closeCtx)
	})
	startup, endStartup := context.WithTimeout(ctx, 30*time.Second)
	defer endStartup()
	if err := client.OpenGateway(startup); err != nil {
		t.Fatal("could not connect the development gateway")
	}
	select {
	case <-ready:
	case <-startup.Done():
		t.Fatal("development guild cache not ready")
	}
	target, err := client.Rest.GetChannel(channel, rest.WithCtx(startup))
	vc, ok := target.(discord.GuildVoiceChannel)
	if err != nil || !ok || vc.GuildID() != guild {
		t.Fatal("voice probe is restricted to a regular channel in the selected test guild")
	}
	endStartup()
	// An empty channel cannot establish the participant encryption epoch used
	// by this test. Wait for a human instead of treating transport-only joins
	// or passthrough audio as proof of working DAVE.
	t.Log("Waiting for a human listener in the selected test voice channel; no slash command is needed")
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	listening := false
	for !listening {
		for _, state := range slices.Collect(client.Caches.VoiceStates(guild)) {
			if voiceChannelID(state) != channel || state.UserID == client.ID() {
				continue
			}
			lookup, done := context.WithTimeout(ctx, 3*time.Second)
			member, err := client.Rest.GetMember(guild, state.UserID, rest.WithCtx(lookup))
			done()
			if err != nil {
				t.Fatal("could not verify the test listener")
			}
			if member != nil && !member.User.Bot {
				listening = true
				break
			}
		}
		if !listening {
			select {
			case <-ctx.Done():
				t.Fatal("no test listener joined before the probe deadline")
			case <-poll.C:
			}
		}
	}
	conn := client.VoiceManager.CreateConn(guild)
	reader := voice.NewOpusReader(bytes.NewReader(audio))
	defer reader.Close()
	playCtx, endPlayback := context.WithCancel(ctx)
	defer endPlayback()
	frames := 0
	err = playVoiceFrames(playCtx, conn, channel, func() ([]byte, error) {
		if frames == 6000 {
			// Exercise cancellation/stop cleanup with audio still available.
			endPlayback()
			return nil, context.Canceled
		}
		frame, err := reader.ProvideOpusFrame()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("test music must contain at least 120 seconds")
		}
		if err == nil {
			frames++
		}
		return frame, err
	}, nil)
	if !errors.Is(err, context.Canceled) || frames != 6000 || ctx.Err() != nil {
		t.Fatalf("live playback did not reach its controlled stop: frames=%d error=%v", frames, err)
	}
	if encrypted.Load() < 6000 {
		t.Fatalf("real DAVE encryption not demonstrated throughout playback: encrypted=%d", encrypted.Load())
	}
	if client.VoiceManager.GetConn(guild) != nil {
		t.Fatal("voice connection still registered after stop")
	}
	t.Logf("LIVE TRANSPORT CHECK: 6000 frames, %d real encrypted attempts, connection removed; audible recovery still requires a listener", encrypted.Load())
}

type liveDAVE struct {
	godave.Session
	encrypted *atomic.Int64
}

func (s *liveDAVE) Encrypt(ssrc uint32, frame, encrypted []byte) (int, error) {
	n, err := s.Session.Encrypt(ssrc, frame, encrypted)
	if err == nil && n > len(frame) {
		s.encrypted.Add(1)
	}
	return n, err
}
