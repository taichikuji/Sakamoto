//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
)

func readStreamTestFrames(ctx context.Context, client *http.Client, target string, copyOpus bool) ([][]byte, error) {
	var result [][]byte
	err := streamAudioFrames(ctx, client, target, copyOpus, func(_ context.Context, next func() ([]byte, error)) error {
		for {
			frame, err := next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			result = append(result, bytes.Clone(frame))
		}
	})
	return result, err
}

func TestMusicSourceReconnectResumesExactRangeWithoutDuplicatingAudio(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	audio, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-stream_loop", "30", "-i", "test-chime.wav", "-t", "8", "-c:a", "libopus", "-frame_duration", "20", "-page_duration", "100000", "-f", "ogg", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var ranges []string
	cut := len(audio) / 2
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cut" {
			mu.Lock()
			ranges = append(ranges, r.Header.Get("Range"))
			first := len(ranges) == 1
			mu.Unlock()
			if first {
				w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
				w.Header().Set("Accept-Ranges", "bytes")
				_, _ = w.Write(audio[:cut])
				// Advertise the full file, then interrupt the source socket. This
				// exercises FFmpeg's real reconnect, not Discord transport retries.
				return
			}
		}
		http.ServeContent(w, r, "audio.ogg", time.Time{}, bytes.NewReader(audio))
	}))
	defer server.Close()
	want, err := readStreamTestFrames(ctx, server.Client(), server.URL+"/whole", true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readStreamTestFrames(ctx, server.Client(), server.URL+"/cut", true)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(got, want) || len(got) < 390 {
		t.Fatalf("resumed audio differs: got %d frames, want %d; ranges=%v", len(got), len(want), ranges)
	}
	if len(ranges) != 2 || ranges[1] != fmt.Sprintf("bytes=%d-", cut) {
		t.Fatalf("did not resume exact byte without replay/EOF loop: %v", ranges)
	}
	t.Logf("recovered at byte %d; all %d Opus packets identical to uninterrupted playback; natural EOF exited", cut, len(got))
}

func TestMusicDoesNotReportFailedEncoderAsNaturalCompletion(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is required")
	}
	wav, err := os.ReadFile("test-chime.wav")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != "Sakamoto (+https://github.com/taichikuji/Sakamoto)" {
			t.Error("stream client identification missing")
		}
		_, _ = w.Write(wav)
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\n'"+ffmpeg+"' \"$@\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn := &testToneConn{ready: true}
	err = playAudioURL(ctx, server.Client(), server.URL, func() (voice.Conn, error) { return conn, nil }, 43, nil)
	if err == nil || !strings.Contains(err.Error(), "audio process failed") || !conn.closed || conn.udp.audio == 0 {
		t.Fatalf("frames=%d closed=%t err=%v", conn.udp.audio, conn.closed, err)
	}
}
