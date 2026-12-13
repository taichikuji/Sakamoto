//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
)

func TestRadioGardenLivePipeline(t *testing.T) {
	query := os.Getenv("SAKAMOTO_CHECK_RADIO_QUERY")
	if query == "" {
		t.Skip("explicit real Radio Garden provider check only")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	garden := &gardenClient{http: integrationHTTP, api: radioGardenAPI}
	station, err := garden.resolve(ctx, &query)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := garden.resolveStream(ctx, station.ID)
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
	err = playAudioURL(play, client, stream, func() (voice.Conn, error) { return conn, nil }, 42, func() { timer = time.AfterFunc(65*time.Second, stop) })
	if !errors.Is(err, context.Canceled) || !conn.closed || conn.udp.audio < 3000 {
		t.Fatalf("actual Radio Garden frames=%d closed=%t err=%v", conn.udp.audio, conn.closed, err)
	}
	u, _ := url.Parse(stream)
	t.Logf("actual Radio Garden: station=%q id=%s host=%s frames=%d; real HTTP/FFmpeg, stand-in voice, no Discord/listening acceptance", station.Title, station.ID, u.Hostname(), conn.udp.audio)
}

func TestRadioGardenLiveBalloonMetadata(t *testing.T) {
	if os.Getenv("SAKAMOTO_CHECK_RADIO_BALLOON") != "1" {
		t.Skip("explicit real random-station metadata check only")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	garden := &gardenClient{http: integrationHTTP, api: radioGardenAPI}
	station, err := garden.resolve(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := garden.resolveStream(ctx, station.ID)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(stream)
	t.Logf("actual balloon metadata: station=%q id=%s host=%s; no playback, Discord or listening acceptance", station.Title, station.ID, u.Hostname())
}
