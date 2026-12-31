//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestMusicMetadataMatchesPinnedPython(t *testing.T) {
	data, err := os.ReadFile("testdata/music-source.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Tracks []struct {
			Input                              musicMetadata
			Requested, Source, Title, Duration string
			Copy                               bool
		}
		Markdown []struct{ Input, Output string }
	}
	if err = json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for i, tt := range fixtures.Tracks {
		if tt.Input.sourceURL(tt.Requested) != tt.Source || tt.Input.title() != tt.Title || tt.Input.duration() != tt.Duration || tt.Input.copyOpus() != tt.Copy {
			t.Errorf("source metadata case %d differs: source=%s title=%s duration=%s copy=%t", i, tt.Input.sourceURL(tt.Requested), tt.Input.title(), tt.Input.duration(), tt.Input.copyOpus())
		}
	}
	for _, tt := range fixtures.Markdown {
		if got := escapeMarkdown(tt.Input); got != tt.Output {
			t.Errorf("Markdown %q: got %q want %q", tt.Input, got, tt.Output)
		}
	}
}

func extractorFixture(t *testing.T, body string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\ncd '"+dir+"'\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

func TestMusicExtractorIsolationCoalescingAndCache(t *testing.T) {
	t.Setenv("TOKEN", "must-not-inherit")
	binary, dir := extractorFixture(t, `test -z "${TOKEN+x}"
test "$HOME" = /tmp
printf x >> calls
sleep 0.05
printf '%s' '{"title":"Real metadata","url":"https://stream.test/a","webpage_url":"https://page.test/a","duration":213,"extractor_key":"Youtube","format_id":"251","acodec":"opus","unused_payload":"not retained"}'
`)
	sources := newMusicSources(t.Context(), binary)
	defer sources.close()
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := sources.resolve(t.Context(), "https://requested.test/a")
			if err != nil || info.title() != "Real metadata" {
				t.Errorf("lookup %v %v", info, err)
			}
		}()
	}
	wg.Wait()
	if _, err := sources.resolve(t.Context(), "https://page.test/a"); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(calls) != "x" {
		t.Fatalf("extractor calls=%q error=%v", calls, err)
	}
	sources.close()
	if _, err = sources.resolve(t.Context(), "https://page.test/a"); !errors.Is(err, context.Canceled) {
		t.Fatal("closed cache returned a track", err)
	}
}

func TestMusicCacheExpiryCapacityAndCopyEligibility(t *testing.T) {
	now := time.Now()
	if got := musicStreamExpiry("https://stream.test/a?expire=2000000000.25", now); !got.Equal(time.UnixMilli(2000000000250).Add(-time.Minute)) {
		t.Fatal(got)
	}
	for _, query := range []string{"", "?expire=invalid", "?expire=NaN", "?expire=Inf"} {
		if got := musicStreamExpiry("https://stream.test/a"+query, now); !got.Equal(now.Add(29 * time.Minute)) {
			t.Fatal(got)
		}
	}
	s := newMusicSources(t.Context(), "unused")
	defer s.close()
	for i := range 300 {
		s.put(fmt.Sprint(i), &musicMetadata{}, now.Add(time.Hour))
	}
	if len(s.cache) != 256 || len(s.order) != 256 {
		t.Fatal("cache not bounded")
	}
	if _, ok := s.cache["0"]; ok {
		t.Fatal("FIFO eviction differs")
	}
	s.prune(now.Add(2 * time.Hour))
	if len(s.cache) != 0 || len(s.order) != 0 {
		t.Fatal("expired metadata retained")
	}
	for _, metadata := range []musicMetadata{{Extractor: "Youtube", Format: "250", Codec: "opus"}, {Extractor: "Generic", Format: "251", Codec: "opus"}, {Extractor: "Youtube", Format: "251", Codec: "aac"}} {
		if metadata.copyOpus() {
			t.Fatal("unconfirmed Opus copy enabled")
		}
	}
}

func TestMusicStopCancelsExtractorChildren(t *testing.T) {
	binary, dir := extractorFixture(t, "sleep 30 &\nprintf '%s' $! > child\nwait\n")
	s := newMusicSources(t.Context(), binary)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.resolve(ctx, "https://requested.test/a"); done <- err }()
	var pid int
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(filepath.Join(dir, "child"))
		pid, _ = strconv.Atoi(string(data))
		if pid > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if pid == 0 {
		s.close()
		t.Fatal("extractor child did not start")
	}
	cancel()
	s.close()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		// Without a container init, PID 1 may delay reaping an already-dead
		// orphan. The runtime Compose service uses init:true to reap it.
		stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if strings.Contains(string(stat), ") Z ") {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("extractor child still running after stop")
}

func TestOneCancelledMusicLookupDoesNotStopAnotherWaiter(t *testing.T) {
	binary, dir := extractorFixture(t, "printf x >> calls\nsleep 0.1\nprintf '%s' '{\"url\":\"https://stream.test/a\"}'\n")
	s := newMusicSources(t.Context(), binary)
	defer s.close()
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 2)
	go func() { _, err := s.resolve(first, "https://requested.test/a"); done <- err }()
	go func() { _, err := s.resolve(t.Context(), "https://requested.test/a"); done <- err }()
	deadline := time.Now().Add(time.Second)
	shared := false
	for time.Now().Before(deadline) {
		s.mu.Lock()
		call := s.lookups["https://requested.test/a"]
		shared = call != nil && call.waiters == 2
		s.mu.Unlock()
		if shared {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !shared {
		t.Fatal("requests never shared their extractor")
	}
	cancel()
	var succeeded, cancelled int
	for range 2 {
		switch err := <-done; {
		case err == nil:
			succeeded++
		case errors.Is(err, context.Canceled):
			cancelled++
		default:
			t.Fatal(err)
		}
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if succeeded != 1 || cancelled != 1 || string(calls) != "x" {
		t.Fatalf("success=%d cancelled=%d calls=%q", succeeded, cancelled, calls)
	}
}

func TestMusicRejectsMalformedAndUnplayableMetadata(t *testing.T) {
	for _, output := range []string{"null", "{}", "invalid", `{"entries":[]}`, `{"entries":[null]}`} {
		binary, _ := extractorFixture(t, "printf '%s' '"+output+"'\n")
		if _, err := extractMusicSource(t.Context(), binary, "https://requested.test/a"); err == nil {
			t.Errorf("accepted %s", output)
		}
	}
}

func TestMusicSearchPreservesQueryAndReusesCasefoldedCache(t *testing.T) {
	binary, dir := extractorFixture(t, `printf '%s\n' "$@" > arguments
printf x >> calls
printf '%s' '{"id":"video","extractor_key":"Youtube","url":"https://stream.test/a","title":"Track","format_id":"251","acodec":"opus"}
{"_type":"playlist"}'
`)
	sources := newMusicSources(t.Context(), binary)
	defer sources.close()
	info, err := sources.resolve(t.Context(), " Straße ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sources.resolve(t.Context(), "STRASSE"); err != nil {
		t.Fatal(err)
	}
	track, err := sources.resolve(t.Context(), "https://www.youtube.com/watch?v=video")
	if err != nil || track.title() != "Track" || !track.copyOpus() || len(info.Entries) != 1 {
		t.Fatalf("metadata differs: %#v %v", track, err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "arguments"))
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if string(calls) != "x" || !strings.Contains(string(args), "--no-flat-playlist\n--check-formats\n") || !strings.HasSuffix(string(args), "--\nytsearch1:Straße\n") {
		t.Fatalf("calls=%q args=%q", calls, args)
	}
	if expires := sources.cache["strasse"].expires; !expires.After(time.Now().Add(28 * time.Minute)) {
		t.Fatal("single search result received playlist expiry", expires)
	}
}

func TestMusicCacheReloadKeepsPlaybackResolver(t *testing.T) {
	binary, _ := extractorFixture(t, `printf '%s' '{"title":"track","url":"https://stream.test/a"}'`)
	s := newMusicSources(t.Context(), binary)
	defer s.close()
	first, cancel := context.WithCancel(t.Context())
	s.resetCache(first)
	resolve := func() {
		t.Helper()
		if _, err := s.resolve(t.Context(), "track"); err != nil {
			t.Fatal(err)
		}
	}
	resolve()
	cancel()
	s.resetCache(t.Context())
	s.disableCache(first)
	if len(s.cache) != 0 {
		t.Fatal("new extension inherited old cache")
	}
	resolve()
	if len(s.cache) == 0 {
		t.Fatal("retiring extension disabled new cache")
	}
	s.disableCache(t.Context())
	resolve()
	if len(s.cache) != 0 {
		t.Fatal("unloaded cache refilled")
	}
}

func TestMusicLookupTimingDoesNotLogQueries(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	binary, _ := extractorFixture(t, `exit 1`)
	s := newMusicSources(t.Context(), binary)
	defer s.close()
	if _, err := s.resolve(t.Context(), "https://example.test/secret"); err == nil {
		t.Fatal("expected extraction failure")
	}
	if !strings.Contains(logs.String(), "music_source_lookup outcome=failed elapsed_ms=") || strings.Contains(logs.String(), "example.test") {
		t.Fatal("expected timing without the requested URL")
	}
}

func TestExtractorPrintsOnlyPlaybackFields(t *testing.T) {
	binary, _ := extractorFixture(t, `for arg; do
 case "$arg" in
 --dump-single-json|--check-formats) exit 1;;
 esac
done
printf '%s\n' '{"_type":"url","title":"First","webpage_url":"https://page.test/1"}' '{"_type":"url","title":"Second","webpage_url":"https://page.test/2"}' '{"_type":"playlist"}'
`)
	info, err := extractMusicSource(t.Context(), binary, "https://page.test/playlist")
	if err != nil {
		t.Fatal(err)
	}
	if info.Type != "playlist" || len(info.Entries) != 2 || info.Entries[1].title() != "Second" {
		t.Fatalf("lost playlist: %#v", info)
	}
}

func TestMusicLargeCaptionMetadataWithYTDLP(t *testing.T) {
	extractor, err := exec.LookPath("yt-dlp")
	if err != nil {
		t.Skip("requires the native image's yt-dlp")
	}
	binary, dir := extractorFixture(t, fmt.Sprintf("exec '%s' --load-info-json info.json \"$@\"\n", extractor))
	// A real search result contained 11 MB of translated captions. Keep
	// the extractor's input large without checking a huge fixture into Git.
	data := `{"id":"test","title":"Lecture","extractor":"youtube","extractor_key":"Youtube","url":"https://stream.test/a.webm","webpage_url":"https://page.test/a","format_id":"251","acodec":"opus","vcodec":"none","automatic_captions":{"en":[{"url":"` + strings.Repeat("x", 9<<20) + `"}]}}`
	if err = os.WriteFile(filepath.Join(dir, "info.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	track, err := extractMusicSource(t.Context(), binary, "https://page.test/a")
	if err != nil {
		t.Fatal(err)
	}
	if track.title() != "Lecture" || !track.copyOpus() || track.URL != "https://stream.test/a.webm" {
		t.Fatal("playback fields lost")
	}
}
