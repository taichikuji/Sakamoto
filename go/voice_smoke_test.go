//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
)

func TestPlayTestTone(t *testing.T) {
	for range 2 {
		conn := &testToneConn{ready: true}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		err := playTestAudio(ctx, conn, 42, testTone)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if conn.channel != 42 || len(conn.speaking) != 2 || conn.speaking[0] != voice.SpeakingFlagMicrophone ||
			conn.speaking[1] != 0 || !conn.closed || conn.udp.audio != 51 || conn.udp.silence != 5 {
			t.Fatalf("unexpected voice lifecycle: %+v", conn)
		}
	}
}

func TestPlayTestToneClosesOnFailure(t *testing.T) {
	for _, tt := range []struct {
		name string
		conn *testToneConn
		want error
	}{
		{"join", &testToneConn{joinErr: context.Canceled}, context.Canceled},
		{"encryption", &testToneConn{}, context.DeadlineExceeded},
		{"write", &testToneConn{ready: true, udp: testToneUDP{err: ioFailure}}, ioFailure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if err := playTestAudio(ctx, tt.conn, 42, testTone); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if !tt.conn.closed || tt.conn.udp.audio != 0 {
				t.Fatalf("failed test did not clean up: %+v", tt.conn)
			}
		})
	}
}

var ioFailure = errors.New("fake UDP write failure")

type testToneConn struct {
	voice.Conn
	channel  snowflake.ID
	speaking []voice.SpeakingFlags
	closed   bool
	ready    bool
	joinErr  error
	udp      testToneUDP
}

func (c *testToneConn) Open(_ context.Context, channel snowflake.ID, _, _ bool) error {
	c.channel = channel
	return c.joinErr
}

func (c *testToneConn) Close(context.Context) { c.closed = true }
func (c *testToneConn) DAVE() godave.Session  { return testDAVE{ready: c.ready} }
func (c *testToneConn) UDP() voice.UDPConn    { return &c.udp }
func (c *testToneConn) SetSpeaking(_ context.Context, flags voice.SpeakingFlags) error {
	c.speaking = append(c.speaking, flags)
	return nil
}

type testDAVE struct {
	godave.Session
	ready bool
}

func (d testDAVE) Ready() bool { return d.ready }

type testToneUDP struct {
	voice.UDPConn
	audio, silence int
	err            error
}

func (u *testToneUDP) Write(frame []byte) (int, error) {
	if u.err != nil {
		return 0, u.err
	}
	if bytes.Equal(frame, voice.SilenceAudioFrame) {
		u.silence++
	} else {
		u.audio++
	}
	return len(frame), nil
}

func TestMountedTestAudio(t *testing.T) {
	audio, name, err := loadTestAudio("test-chime.opusframes")
	if err != nil || name != "mounted test clip" {
		t.Fatalf("mounted clip: %q, %v", name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	conn := &testToneConn{ready: true}
	if err := playTestAudio(ctx, conn, 42, audio); err != nil {
		t.Fatal(err)
	}
	if conn.udp.audio != 46 || conn.udp.silence != 5 || !conn.closed {
		t.Fatalf("unexpected mounted clip lifecycle: %+v", conn)
	}
	audio, name, err = loadTestAudio(filepath.Join(t.TempDir(), "absent.opusframes"))
	if err != nil || name != "built-in beep" || !bytes.Equal(audio, testTone) {
		t.Fatalf("built-in fallback: %q, %v", name, err)
	}
}

func TestRejectMalformedTestAudio(t *testing.T) {
	frame := []byte{2, 0, 0, 0, 0xfc, 0xff}
	for name, audio := range map[string][]byte{
		"empty":           nil,
		"partial header":  frame[:3],
		"partial frame":   frame[:5],
		"oversize frame":  {0xff, 0xff, 0xff, 0xff, 0xfc},
		"wrong duration":  {2, 0, 0, 0, 0xf4, 0xff},
		"multi-frame":     {2, 0, 0, 0, 0xfd, 0xff},
		"too many frames": bytes.Repeat(frame, maxTestAudioFrames+1),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.opusframes")
			if err := os.WriteFile(path, audio, 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := loadTestAudio(path); err == nil {
				t.Fatal("invalid clip accepted")
			}
		})
	}
}

func TestLongLocalTrackBounds(t *testing.T) {
	frame := []byte{2, 0, 0, 0, 0xfc, 0xff}
	if err := validateTestAudio(bytes.Repeat(frame, maxTestAudioFrames)); err != nil {
		t.Fatal(err)
	}
}

func TestPlaybackCancellationClosesConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := &testToneConn{ready: true}
	reads := 0
	err := playVoiceFrames(ctx, conn, 42, func() ([]byte, error) {
		reads++
		if reads == 2 {
			cancel()
		}
		return []byte{0xfc, 0xff}, nil
	}, nil)
	if !errors.Is(err, context.Canceled) || !conn.closed || conn.udp.audio != 1 {
		t.Fatalf("cancellation: err=%v, conn=%+v", err, conn)
	}
}

func TestVoiceTestSessionOwnership(t *testing.T) {
	var session voiceTestSession
	var wg sync.WaitGroup
	accepted := make(chan context.Context, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ctx, ok := session.begin(context.Background(), 42); ok {
				accepted <- ctx
			}
		}()
	}
	wg.Wait()
	close(accepted)
	if len(accepted) != 1 {
		t.Fatalf("active players = %d, want 1", len(accepted))
	}
	first := <-accepted
	if session.stop(99) || first.Err() != nil {
		t.Fatal("another channel stopped playback")
	}
	if !session.stop(42) || first.Err() != context.Canceled {
		t.Fatal("stop did not cancel playback")
	}
	if _, ok := session.begin(context.Background(), 42); ok {
		t.Fatal("replacement started before cleanup")
	}
	session.end(first)
	second, ok := session.begin(context.Background(), 42)
	if !ok {
		t.Fatal("could not start after cleanup")
	}
	session.end(first)
	if second.Err() != nil {
		t.Fatal("stale completion cancelled the replacement")
	}
	session.end(second)
	session.wait()
	if _, ok := session.begin(context.Background(), 42); ok {
		t.Fatal("started after shutdown")
	}
}

func TestVoiceTestShutdownWaitsForCleanup(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	var session voiceTestSession
	ctx, ok := session.begin(parent, 42)
	if !ok {
		t.Fatal("could not start")
	}
	done := make(chan struct{})
	go func() { session.wait(); close(done) }()
	cancel()
	select {
	case <-done:
		t.Fatal("shutdown returned before cleanup")
	default:
	}
	session.end(ctx)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not finish")
	}
}
