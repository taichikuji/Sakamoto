//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAudioSourceRejectsIgnoredChangedOrIncorrectRanges(t *testing.T) {
	for _, reply := range []struct {
		name, contentRange string
		status             int
	}{
		{"ignored", "", 200},
		{"wrong offset", "bytes 0-3/8", 206},
		{"changed length", "bytes 4-9/10", 206},
		{"changed ETag", "bytes 4-7/8", 206},
		{"short range", "bytes 4-5/8", 206},
		{"missing range", "", 206},
	} {
		t.Run(reply.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Content-Length", "8")
					w.Header().Set("ETag", `"original"`)
					io.WriteString(w, "1234")
					return
				}
				if r.Header.Get("Range") != "bytes=4-" || r.Header.Get("If-Range") != `"original"` {
					t.Errorf("resume request lost position/validator: %v", r.Header)
				}
				if reply.name == "changed ETag" {
					w.Header().Set("ETag", `"replacement"`)
				}
				w.Header().Set("Content-Range", reply.contentRange)
				w.WriteHeader(reply.status)
				io.WriteString(w, "12345678")
			}))
			defer server.Close()
			source, err := openAudioSource(t.Context(), server.Client(), server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			data, err := io.ReadAll(source)
			if err == nil || !strings.Contains(err.Error(), "could not resume") || string(data) != "1234" || calls.Load() != 2 {
				t.Fatalf("source replayed or hid failure: data=%q calls=%d err=%v", data, calls.Load(), err)
			}
		})
	}
}

func TestAudioSourceNormalChunkedEOFDoesNotReconnect(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.(http.Flusher).Flush()
		io.WriteString(w, "finite chunked body")
	}))
	defer server.Close()
	source, err := openAudioSource(t.Context(), server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if source.length != -1 {
		t.Fatal("fixture did not exercise unknown length")
	}
	data, err := io.ReadAll(source)
	if err != nil || string(data) != "finite chunked body" || calls.Load() != 1 {
		t.Fatalf("normal EOF looped: %q calls=%d err=%v", data, calls.Load(), err)
	}
}

func TestAudioSourceCloseCancelsAConcurrentResume(t *testing.T) {
	entered := make(chan struct{})
	exited := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "8")
			io.WriteString(w, "1234")
			return
		}
		defer close(exited)
		close(entered)
		<-r.Context().Done()
	}))
	defer server.Close()
	source, err := openAudioSource(t.Context(), server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	finished := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, source); finished <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("resume never requested")
	}
	source.Close()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("close error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("resume worker survived close")
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("upstream survived close")
	}
}

func TestAudioSourceRetriesOnlyABoundedNumberOfTimes(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "8")
			io.WriteString(w, "1234")
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	source, err := openAudioSource(ctx, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	data, err := io.ReadAll(source)
	if err == nil || string(data) != "1234" || calls.Load() != 5 || ctx.Err() != nil {
		t.Fatalf("unbounded retries or replay: %q calls=%d err=%v ctx=%v", data, calls.Load(), err, ctx.Err())
	}
}

func TestAudioSourceHidesSignedURLsOnFailure(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	_, err := openAudioSource(t.Context(), server.Client(), server.URL+"/token?signature=secret")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unexpected request failure: %v", err)
	}
}

func TestAudioOpenRetriesOnlyTransientFailures(t *testing.T) {
	for _, tc := range []struct {
		status   int
		attempts int
	}{{http.StatusForbidden, 1}, {http.StatusNotFound, 1}, {http.StatusBadGateway, 3}} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(tc.status) }))
		_, err := openAudioSource(t.Context(), server.Client(), server.URL)
		server.Close()
		if err == nil || int(calls.Load()) != tc.attempts {
			t.Fatalf("HTTP %d calls=%d err=%v", tc.status, calls.Load(), err)
		}
	}
}
