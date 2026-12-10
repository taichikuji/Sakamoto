//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

func playAudioURL(ctx context.Context, client *http.Client, streamURL string, connection func() (voice.Conn, error), channel snowflake.ID, started func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Limit both startup and an ongoing stall without putting a short total
	// timeout on the HTTP response, whose body is the continuous broadcast.
	watchdog := time.AfterFunc(20*time.Second, cancel)
	defer watchdog.Stop()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("audio stream returned HTTP %d", res.StatusCode)
	}

	// FFmpeg decodes audio bytes only; it never receives a network URL.
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error",
		"-protocol_whitelist", "pipe", "-format_whitelist", "mp3,aac,ogg,flac,wav", "-i", "pipe:0", "-map", "0:a:0", "-map_metadata", "-1",
		"-ac", "2", "-ar", "48000", "-c:a", "libopus", "-frame_duration", "20",
		"-page_duration", "100000", "-f", "ogg", "pipe:1")
	cmd.Stdin = res.Body
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		cancel()
		res.Body.Close()
		cmd.Wait()
	}()

	frames := oggOpus{src: out}
	first, err := frames.next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("audio stream produced no audio")
		}
		return err
	}
	watchdog.Reset(25 * time.Second) // Let Discord complete its voice/DAVE handshake.
	conn, err := connection()
	if err != nil {
		return err
	}
	return playVoiceFrames(ctx, conn, channel, func() ([]byte, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		watchdog.Reset(15 * time.Second)
		if first != nil {
			frame := first
			first = nil
			return frame, nil
		}
		return frames.next()
	}, started)
}
