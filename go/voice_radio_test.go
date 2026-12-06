//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
)

func TestRadioPlaybackAndCancellation(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is required for radio playback")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	streamURL := radioURL
	if os.Getenv("SAKAMOTO_CHECK_LIVE_RADIO") != "1" {
		mp3, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-stream_loop", "12",
			"-i", "test-chime.wav", "-f", "mp3", "pipe:1").Output()
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = io.Copy(w, bytes.NewReader(mp3))
		}))
		defer srv.Close()
		streamURL = srv.URL
	}
	play, stop := context.WithCancel(ctx)
	defer stop()
	conn := &testToneConn{ready: true}
	started := false
	err = playRadio(play, streamURL, func() (voice.Conn, error) { return conn, nil }, 42, func() {
		started = true
		time.AfterFunc(500*time.Millisecond, stop)
	})
	if !errors.Is(err, context.Canceled) || !started || !conn.closed || conn.channel != 42 || conn.udp.audio < 10 {
		t.Fatalf("radio did not stream and disconnect: frames=%d, started=%t, closed=%t, error=%v", conn.udp.audio, started, conn.closed, err)
	}
	t.Logf("sent %d audio frames before cancellation", conn.udp.audio)
}

func TestRadioRejectsFailedResponseBeforeJoining(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	err := playRadio(context.Background(), srv.URL, func() (voice.Conn, error) {
		t.Fatal("joined voice before audio was ready")
		return nil, nil
	}, 42, func() { t.Fatal("reported that radio started") })
	if err == nil {
		t.Fatal("accepted unavailable station")
	}
}
