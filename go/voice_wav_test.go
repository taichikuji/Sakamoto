//go:build voicesmoke

package main

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestMountedWAV(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg is required for the WAV playback test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	audio, label, err := loadMountedTestAudio(ctx, "test-chime")
	if err != nil || label != "mounted WAV test clip" {
		t.Fatalf("mounted WAV: %q, %v", label, err)
	}
	conn := &testToneConn{ready: true}
	if err := playTestAudio(ctx, conn, 42, audio); err != nil {
		t.Fatal(err)
	}
	if conn.udp.audio != 26 || conn.udp.silence != 5 || !conn.closed {
		t.Fatalf("unexpected WAV playback lifecycle: %+v", conn)
	}
}

func TestFullLengthWAVFitsPlaybackLimit(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg is required")
	}
	path := filepath.Join(t.TempDir(), "three-minutes.wav")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono", "-t", "180", "-c:a", "pcm_s16le", path).CombinedOutput(); err != nil {
		t.Fatalf("generate WAV: %v: %s", err, out)
	}
	audio, err := loadTestWAV(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	frames := 0
	for len(audio) > 0 {
		n := int(binary.LittleEndian.Uint32(audio[:4]))
		audio = audio[4+n:]
		frames++
	}
	if frames != maxTestAudioFrames {
		t.Fatalf("frames = %d, want %d", frames, maxTestAudioFrames)
	}
}

func TestBadMountedWAVDoesNotFallBack(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg is required for the WAV error test")
	}
	base := filepath.Join(t.TempDir(), "test-audio")
	if err := os.WriteFile(base+".wav", []byte("not audio"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := loadMountedTestAudio(ctx, base); err == nil {
		t.Fatal("invalid WAV was accepted")
	}

	cancel()
	if _, _, err := loadMountedTestAudio(ctx, "test-chime"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled conversion: %v", err)
	}
}

func TestRejectTruncatedOggPage(t *testing.T) {
	for _, ogg := range [][]byte{[]byte("OggS"), append([]byte("OggS"), make([]byte, 22)...), append(append([]byte("OggS"), make([]byte, 22)...), 1, 4, 1)} {
		if _, err := readTestOpus(ogg); err == nil {
			t.Fatal("truncated Ogg page was accepted")
		}
	}
}
