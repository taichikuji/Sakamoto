//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestHLSFFmpegIdentityKey(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("local-test-key!!"), 0600); err != nil {
		t.Fatal(err)
	}
	info := filepath.Join(dir, "keyinfo")
	if err := os.WriteFile(info, []byte("key\n"+key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-stream_loop", "10", "-i", "test-chime.wav", "-t", "3", "-c:a", "aac", "-hls_time", "1", "-hls_key_info_file", info, filepath.Join(dir, "index.m3u8")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	server := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer server.Close()
	frames, err := readStreamTestFrames(t.Context(), server.Client(), server.URL+"/index.m3u8", false)
	if err != nil || len(frames) < 145 {
		t.Fatalf("%d frames, %v", len(frames), err)
	}
}

func TestHLSRotatingKeys(t *testing.T) {
	mux := http.NewServeMux()
	for i, name := range []string{"a", "b"} {
		key := bytes.Repeat([]byte(name), 16)
		block, _ := aes.NewCipher(key)
		iv := make([]byte, 16)
		binary.BigEndian.PutUint64(iv[8:], uint64(300+i))
		body := append([]byte(name), bytes.Repeat([]byte{15}, 15)...)
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(body, body)
		mux.HandleFunc("/key"+name, func(w http.ResponseWriter, _ *http.Request) { w.Write(key) })
		mux.HandleFunc("/"+name, func(w http.ResponseWriter, _ *http.Request) { w.Write(body) })
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `#EXTM3U
#EXT-X-MEDIA-SEQUENCE:300
#EXT-X-KEY:METHOD=AES-128,URI="keya"
a
#EXT-X-KEY:URI="keyb",METHOD=AES-128,KEYFORMAT="identity",IV=0x12d
b
#EXT-X-KEY:METHOD=NONE
keya
#EXT-X-ENDLIST
`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	src, err := openAudioSource(t.Context(), server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	got, err := io.ReadAll(audioInput(src, false))
	if err != nil || string(got) != "abaaaaaaaaaaaaaaaa" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestHLSKeyRequestCancelledWithSource(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\nsegment\n#EXT-X-ENDLIST\n")
		case "/key":
			close(started)
			<-r.Context().Done()
			close(stopped)
		default:
			t.Error("segment requested without key")
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	src, err := openAudioSource(ctx, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	done := make(chan error, 1)
	go func() { _, err := io.ReadAll(audioInput(src, false)); done <- err }()
	select {
	case <-started:
		src.Close()
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
