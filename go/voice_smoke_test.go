//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"errors"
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
		err := playTestTone(ctx, conn, 42)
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
			if err := playTestTone(ctx, tt.conn, 42); !errors.Is(err, tt.want) {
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
