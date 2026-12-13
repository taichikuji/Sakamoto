//go:build voicesmoke

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
)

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
