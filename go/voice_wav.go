//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

func loadTestWAV(ctx context.Context, path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	const sizeLimit = 40 << 20
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > sizeLimit {
		return nil, errors.New("test WAV must be a regular file no larger than 40 MiB")
	}

	// Reserve one packet for libopus's final padding when limiting input duration.
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error",
		"-protocol_whitelist", "pipe", "-f", "wav", "-i", "pipe:0",
		"-map", "0:a:0", "-ac", "2", "-ar", "48000", "-c:a", "libopus",
		"-frame_duration", "20", "-t", fmt.Sprint(float64(maxTestAudioFrames-1)/50), "-f", "ogg", "pipe:1")
	cmd.Stdin = io.LimitReader(file, sizeLimit)
	ogg, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("convert test WAV: %w", err)
	}
	return readTestOpus(ogg)
}

// readTestOpus converts local FFmpeg output to the smoke test's framed format.
func readTestOpus(ogg []byte) ([]byte, error) {
	frames := oggOpus{src: bytes.NewReader(ogg)}
	var audio []byte
	for n := 0; ; n++ {
		packet, err := frames.next()
		if errors.Is(err, io.EOF) {
			return audio, validateTestAudio(audio)
		}
		if err != nil {
			return nil, err
		}
		if n == maxTestAudioFrames {
			return nil, errors.New("test clip is longer than three minutes")
		}
		audio = binary.LittleEndian.AppendUint32(audio, uint32(len(packet)))
		audio = append(audio, packet...)
	}
}
