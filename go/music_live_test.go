//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
)

// Real extractor, HTTP stream and FFmpeg; deliberately no Discord claim.
func TestMusicLiveURLPipeline(t *testing.T) {
	query := os.Getenv("SAKAMOTO_CHECK_MUSIC_URL")
	if query == "" {
		t.Skip("explicit real media provider check only")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	sources := newMusicSources(ctx, "yt-dlp")
	defer sources.close()
	info, err := sources.resolve(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	track, err := info.first()
	if err != nil {
		t.Fatal(err)
	}
	client := streamHTTPClient()
	defer client.CloseIdleConnections()
	conn := &testToneConn{ready: true}
	play, stop := context.WithCancel(ctx)
	defer stop()
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	err = playResolvedAudioURL(play, client, track.URL, track.copyOpus(), func() (voice.Conn, error) { return conn, nil }, 42, func() { timer = time.AfterFunc(65*time.Second, stop) })
	if !errors.Is(err, context.Canceled) || !conn.closed || conn.udp.audio < 3000 {
		t.Fatalf("provider pipeline frames=%d closed=%t error=%v", conn.udp.audio, conn.closed, err)
	}
	t.Logf("real provider/FFmpeg: title=%q duration=%s copy=%t frames=%d; no Discord or human listening in this check", track.title(), track.duration(), track.copyOpus(), conn.udp.audio)
}
