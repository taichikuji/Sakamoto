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

	const sizeLimit = 5 << 20
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > sizeLimit {
		return nil, errors.New("test WAV must be a regular file no larger than 5 MiB")
	}

	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error",
		"-protocol_whitelist", "pipe", "-f", "wav", "-i", "pipe:0",
		"-map", "0:a:0", "-ac", "2", "-ar", "48000", "-c:a", "libopus",
		"-frame_duration", "20", "-frames:a", "250", "-f", "ogg", "pipe:1")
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

// Translate only FFmpeg's local Ogg output to the packet format used by the voice test.
func readTestOpus(ogg []byte) ([]byte, error) {
	var audio, packet []byte
	packets := 0
	for len(ogg) != 0 {
		if len(ogg) < 27 || string(ogg[:4]) != "OggS" || ogg[4] != 0 {
			return nil, errors.New("invalid Ogg page")
		}
		end := 27 + int(ogg[26])
		if end > len(ogg) {
			return nil, io.ErrUnexpectedEOF
		}
		sizes := ogg[27:end]
		ogg = ogg[end:]
		for _, size := range sizes {
			if int(size) > len(ogg) {
				return nil, io.ErrUnexpectedEOF
			}
			packet = append(packet, ogg[:size]...)
			ogg = ogg[size:]
			if size == 255 {
				continue
			}
			switch packets {
			case 0:
				if !bytes.HasPrefix(packet, []byte("OpusHead")) {
					return nil, errors.New("missing Opus header")
				}
			case 1:
				if !bytes.HasPrefix(packet, []byte("OpusTags")) {
					return nil, errors.New("missing Opus tags")
				}
			default:
				audio = binary.LittleEndian.AppendUint32(audio, uint32(len(packet)))
				audio = append(audio, packet...)
			}
			packets++
			packet = packet[:0]
		}
	}
	if len(packet) != 0 {
		return nil, io.ErrUnexpectedEOF
	}
	if err := validateTestAudio(audio); err != nil {
		return nil, err
	}
	return audio, nil
}
