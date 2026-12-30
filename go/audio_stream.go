//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func streamAudioFrames(ctx context.Context, client *http.Client, streamURL string, copyOpus, live bool, consume func(context.Context, func() ([]byte, error)) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Limit both startup and an ongoing stall without putting a short total
	// timeout on the HTTP response, whose body is the continuous broadcast.
	watchdog := time.AfterFunc(20*time.Second, cancel)
	defer watchdog.Stop()

	source, err := openAudioSource(ctx, client, streamURL)
	if err != nil {
		return err
	}
	defer source.Close()

	// FFmpeg decodes audio bytes only; it never receives a network URL.
	args := []string{"-nostdin", "-v", "error",
		"-protocol_whitelist", "pipe", "-format_whitelist", "mp3,aac,ogg,flac,wav,matroska,webm,mov,mpegts", "-i", "pipe:0", "-map", "0:a:0", "-map_metadata", "-1"}
	if copyOpus {
		args = append(args, "-c:a", "copy")
	} else {
		args = append(args, "-ac", "2", "-ar", "48000", "-c:a", "libopus", "-frame_duration", "20")
	}
	args = append(args, "-page_duration", "100000", "-f", "ogg", "pipe:1")
	input := audioInput(source, live)
	var cmd *exec.Cmd
	var frames oggOpus
	start := func() error {
		cmd = exec.CommandContext(ctx, "ffmpeg", args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "LANG=C.UTF-8"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = time.Second
		cmd.Stdin = input
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		frames = oggOpus{src: out}
		return nil
	}
	if err := start(); err != nil {
		return err
	}
	defer func() {
		if cmd == nil {
			return
		}
		cancel()
		source.Close()
		cmd.Wait()
	}()

	first, err := frames.next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("audio stream produced no audio")
		}
		return err
	}
	watchdog.Stop()
	return consume(ctx, func() ([]byte, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if first != nil {
			frame := first
			first = nil
			return frame, nil
		}
		// Bound a stalled read, not a deliberate pause or DAVE recovery.
		watchdog.Reset(15 * time.Second)
		defer watchdog.Stop()
		frame, err := frames.next()
		if err != io.EOF {
			return frame, err
		}
		// Wait joins the stdin pump. Only an explicit HLS boundary with
		// a successful encoder exit may continue on the same voice session.
		err = cmd.Wait()
		cmd = nil
		if err == nil {
			return nil, io.EOF
		}
		if !errors.Is(err, errHLSMapChange) {
			return nil, fmt.Errorf("audio process failed: %w", err)
		}
		if err := start(); err != nil {
			cmd = nil
			return nil, err
		}
		frame, err = frames.next()
		if err == io.EOF {
			return nil, errors.New("HLS map produced no audio")
		}
		return frame, err
	})
}

func isOpus20ms(packet []byte) bool {
	if len(packet) < 2 || len(packet) > 1275 || packet[0]&3 != 0 {
		return false
	}
	config := packet[0] >> 3
	return (config < 12 && config%4 == 1) ||
		(config >= 12 && config < 16 && config%2 == 1) ||
		(config >= 16 && config%4 == 3)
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
