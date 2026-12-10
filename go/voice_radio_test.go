//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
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
	streamURL := "https://stream-uk1.radioparadise.com/mp3-128"
	if os.Getenv("SAKAMOTO_CHECK_LIVE_RADIO") != "1" {
		mp3, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-stream_loop", "12",
			"-i", "test-chime.wav", "-f", "mp3", "pipe:1").Output()
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/search":
				if r.URL.Query().Get("q") != "Ràdio 3 & jazz" {
					http.Error(w, "bad search", http.StatusBadRequest)
					return
				}
				io.WriteString(w, `{"hits":{"hits":[{"_source":{"type":"place"}},{"_source":{"page":{"type":"channel","url":"/listen/no/no%2Fid"}}},{"_source":{"page":{"type":"channel","title":"Ràdio 3","url":"/listen/radio-3/abc_123"}}}]}}`)
			case "/ara/content/listen/abc_123/channel.mp3":
				http.Redirect(w, r, "/stream", http.StatusFound)
			case "/stream":
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = io.Copy(w, bytes.NewReader(mp3))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		title, url, err := searchRadioGarden(ctx, srv.Client(), srv.URL, "Ràdio 3 & jazz")
		if err != nil || title != "Ràdio 3" {
			t.Fatalf("search = %q, %v", title, err)
		}
		streamURL = url
	}
	play, stop := context.WithCancel(ctx)
	defer stop()
	conn := &testToneConn{ready: true}
	started := false
	err = playAudioURL(play, http.DefaultClient, streamURL, func() (voice.Conn, error) { return conn, nil }, 42, func() {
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
	err := playAudioURL(context.Background(), srv.Client(), srv.URL, func() (voice.Conn, error) {
		t.Fatal("joined voice before audio was ready")
		return nil, nil
	}, 42, func() { t.Fatal("reported that radio started") })
	if err == nil {
		t.Fatal("accepted unavailable station")
	}
}

func TestGardenSearchDistinguishesNoMatchAndBlocked(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			io.WriteString(w, `{"hits":{"hits":[]}}`)
		}))
		_, _, err := searchRadioGarden(context.Background(), srv.Client(), srv.URL, "no match")
		srv.Close()
		if err == nil || errors.Is(err, errStationNotFound) != (status == http.StatusOK) {
			t.Fatalf("HTTP %d: unexpected error: %v", status, err)
		}
	}
}

func TestRadioStreamRejectsNonPublicAddresses(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "::ffff:127.0.0.1", "10.0.1.1", "169.254.169.254", "100.64.10.1", "fd00::10", "2002:7f00:1::1", "64:ff9b::a00:1"} {
		if publicAudioIP(netip.MustParseAddr(address)) {
			t.Errorf("accepted %s", address)
		}
	}
	for _, address := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !publicAudioIP(netip.MustParseAddr(address)) {
			t.Errorf("rejected %s", address)
		}
	}
}
