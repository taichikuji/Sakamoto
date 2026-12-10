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

// oggOpus reads one packet at a time from FFmpeg. The returned packet is valid
// until the next call. Ogg pages and headers are bounded even for a live stream.
type oggOpus struct {
	src                    io.Reader
	page                   [255 * 255]byte
	laces                  [255]byte
	sizes, payload, packet []byte
	headers                int
}

func (o *oggOpus) next() ([]byte, error) {
	o.packet = o.packet[:0]
	for {
		if len(o.sizes) == 0 {
			var h [27]byte
			if _, err := io.ReadFull(o.src, h[:]); err != nil {
				if errors.Is(err, io.EOF) && len(o.packet) != 0 {
					return nil, io.ErrUnexpectedEOF
				}
				return nil, err
			}
			if string(h[:4]) != "OggS" || h[4] != 0 || (h[5]&1 != 0) != (len(o.packet) != 0) {
				return nil, errors.New("invalid Ogg page")
			}
			o.sizes = o.laces[:int(h[26])]
			if _, err := io.ReadFull(o.src, o.sizes); err != nil {
				return nil, io.ErrUnexpectedEOF
			}
			n := 0
			for _, size := range o.sizes {
				n += int(size)
			}
			o.payload = o.page[:n]
			if _, err := io.ReadFull(o.src, o.payload); err != nil {
				return nil, io.ErrUnexpectedEOF
			}
			continue
		}
		size := int(o.sizes[0])
		o.sizes = o.sizes[1:]
		if len(o.packet)+size > 65536 {
			return nil, errors.New("oversized Ogg packet")
		}
		o.packet = append(o.packet, o.payload[:size]...)
		o.payload = o.payload[size:]
		if size == 255 {
			continue
		}
		if o.headers < 2 {
			header := [2]string{"OpusHead", "OpusTags"}[o.headers]
			if !bytes.HasPrefix(o.packet, []byte(header)) {
				return nil, errors.New("missing " + header)
			}
			o.headers++
			o.packet = o.packet[:0]
			continue
		}
		if !isOpus20ms(o.packet) {
			return nil, errors.New("expected a single 20 ms Opus frame")
		}
		return o.packet, nil
	}
}
