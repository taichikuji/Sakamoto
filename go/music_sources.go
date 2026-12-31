//go:build voicesmoke

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/text/cases"
)

type musicMetadata struct {
	Type           string           `json:"_type,omitempty"`
	ID             string           `json:"id,omitempty"`
	Extractor      string           `json:"extractor_key,omitempty"`
	WebpageURL     string           `json:"webpage_url,omitempty"`
	OriginalURL    string           `json:"original_url,omitempty"`
	URL            string           `json:"url,omitempty"`
	Title          *string          `json:"title,omitempty"`
	Duration       json.RawMessage  `json:"duration,omitempty"`
	DurationString string           `json:"duration_string,omitempty"`
	Codec          string           `json:"acodec,omitempty"`
	Format         string           `json:"format_id,omitempty"`
	Entries        []*musicMetadata `json:"entries,omitempty"`
}

func (m *musicMetadata) first() (*musicMetadata, error) {
	if m.Entries == nil {
		return m, nil
	}
	for _, entry := range m.Entries {
		if entry != nil {
			return entry, nil
		}
	}
	return nil, errors.New("no results found")
}

func (m *musicMetadata) sourceURL(requested string) string {
	for _, value := range []string{m.WebpageURL, m.OriginalURL} {
		if value != "" {
			return value
		}
	}
	if (m.Extractor == "Youtube" || m.Extractor == "YoutubeSearch") && m.ID != "" {
		return "https://www.youtube.com/watch?v=" + m.ID
	}
	if u, err := directAudioURL(requested); err == nil {
		return u.String()
	}
	return m.URL
}

func (m *musicMetadata) title() string {
	if m.Title == nil {
		return "Unknown Title"
	}
	return *m.Title
}

func (m *musicMetadata) duration() string {
	if m.DurationString != "" {
		return m.DurationString
	}
	var value float64
	if len(m.Duration) == 0 || m.Duration[0] == '"' || json.Unmarshal(m.Duration, &value) != nil || string(m.Duration) == "null" || value < 0 || value > math.MaxInt64/1e9 {
		return "N/A"
	}
	seconds := int64(value)
	if seconds >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

func (m *musicMetadata) copyOpus() bool {
	return m.Extractor == "Youtube" && m.Format == "251" && m.Codec == "opus"
}

func musicStreamExpiry(rawURL string, now time.Time) time.Time {
	u, err := url.Parse(rawURL)
	if err == nil {
		value, err := strconv.ParseFloat(u.Query().Get("expire"), 64)
		if err == nil && !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && value <= 1e12 {
			return time.UnixMilli(int64(value * 1000)).Add(-time.Minute)
		}
	}
	return now.Add(29 * time.Minute)
}

func extractMusicSource(ctx context.Context, binary, query string) (*musicMetadata, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("empty music query")
	}
	target, options := query, []string{"--flat-playlist"}
	if _, err := directAudioURL(query); err != nil {
		// Check the selected search format before caching it. Do not probe
		// arbitrary input URLs or each flat playlist entry.
		target, options = "ytsearch1:"+query, []string{"--no-flat-playlist", "--check-formats"}
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--ignore-config", "--no-cache-dir", "--no-plugin-dirs",
		"--no-warnings", "--quiet", "--skip-download", "--force-ipv4",
		// Full extractor JSON includes multi-megabyte translated subtitles.
		// Print one compact record per track, then a marker for playlists.
		"--print", "%(.{_type,id,extractor_key,webpage_url,original_url,url,title,duration,duration_string,acodec,format_id})j",
		"--print", "playlist:%(.{_type})j",
		"--socket-timeout", "10", "--retries", "1", "--playlist-end", "50",
		"-f", "ba[acodec=opus]/ba[ext=m4a]/bestaudio/best")
	cmd.Args = append(cmd.Args, options...)
	cmd.Args = append(cmd.Args, "--", target)
	// yt-dlp's standalone executable can spawn a child. Cancel the entire
	// process group, including probes, and never inherit bot credentials.
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/tmp", "LANG=C.UTF-8"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	const limit = 8 << 20
	data, readErr := io.ReadAll(io.LimitReader(out, limit+1))
	if readErr != nil || len(data) > limit {
		cancel()
	}
	err = cmd.Wait()
	if len(data) > limit {
		return nil, errors.New("extractor output exceeded size limit")
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if readErr != nil {
		return nil, errors.New("invalid extractor output")
	}
	if err != nil {
		return nil, fmt.Errorf("extract audio: %w", err)
	}
	return decodeMusicMetadata(data)
}

func decodeMusicMetadata(data []byte) (*musicMetadata, error) {
	var tracks []*musicMetadata
	for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte{'\n'}) {
		var track *musicMetadata
		if json.Unmarshal(line, &track) != nil || track == nil {
			return nil, errors.New("invalid extractor metadata")
		}
		if track.Type == "playlist" || track.Type == "multi_video" {
			if len(tracks) == 0 {
				return nil, errors.New("no results found")
			}
			track.Entries = tracks
			return track, nil
		}
		if len(tracks) == 50 {
			return nil, errors.New("too many extractor entries")
		}
		tracks = append(tracks, track)
	}
	if len(tracks) != 1 || tracks[0].URL == "" {
		return nil, errors.New("extractor returned no playable URL")
	}
	return tracks[0], nil
}

type cachedMusic struct {
	info    *musicMetadata
	expires time.Time
}
type musicLookup struct {
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	waiters  int
	info     *musicMetadata
	err      error
	finished bool
}
type musicSources struct {
	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	cache      map[string]cachedMusic
	cacheOwner context.Context
	order      []string
	lookups    map[string]*musicLookup
	workers    sync.WaitGroup
	closed     bool
	binary     string
}

func newMusicSources(ctx context.Context, binary string) *musicSources {
	ctx, cancel := context.WithCancel(ctx)
	return &musicSources{ctx: ctx, cancel: cancel, binary: binary, cache: make(map[string]cachedMusic), lookups: make(map[string]*musicLookup)}
}

func (s *musicSources) resetCache(owner context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cacheOwner = owner
	s.cache = make(map[string]cachedMusic)
	s.order = nil
	clear(s.lookups)
}

func (s *musicSources) disableCache(owner context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cacheOwner == owner {
		s.cacheOwner = nil
		s.cache = nil
		s.order = nil
		clear(s.lookups)
	}
}

func musicSourceKey(query string) string {
	key := strings.TrimSpace(query)
	if _, err := directAudioURL(key); err != nil {
		return cases.Fold().String(key)
	}
	return key
}

func (s *musicSources) resolve(ctx context.Context, query string) (*musicMetadata, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := musicSourceKey(query)
	s.mu.Lock()
	if s.closed || s.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, context.Canceled
	}
	s.prune(time.Now())
	if entry, ok := s.cache[key]; ok {
		s.mu.Unlock()
		return entry.info, nil
	}
	call := s.lookups[key]
	if call == nil || call.ctx.Err() != nil {
		work, cancel := context.WithCancel(s.ctx)
		call = &musicLookup{ctx: work, cancel: cancel, done: make(chan struct{})}
		s.lookups[key] = call
		s.workers.Add(1)
		go s.lookup(key, strings.TrimSpace(query), call)
	}
	call.waiters++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		call.waiters--
		last := call.waiters == 0 && !call.finished
		if last {
			call.cancel()
		}
		s.mu.Unlock()
		if last {
			// /stop must not finish while its final extractor is still alive.
			// Another shared waiter keeps its own extraction running.
			<-call.done
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-call.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return call.info, call.err
	}
}

func (s *musicSources) lookup(key, query string, call *musicLookup) {
	defer s.workers.Done()
	defer call.cancel()
	started := time.Now()
	info, err := extractMusicSource(call.ctx, s.binary, query)
	outcome := "ok"
	if call.ctx.Err() != nil {
		outcome = "cancelled"
	} else if err != nil {
		outcome = "failed"
	}
	slog.Info("music_source_lookup", "outcome", outcome, "elapsed_ms", time.Since(started).Milliseconds())
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.lookups[key] == call
	if current {
		delete(s.lookups, key)
	}
	if current && s.cache != nil && err == nil && call.ctx.Err() == nil && !s.closed {
		now := time.Now()
		expires := now.Add(15 * time.Minute)
		_, urlErr := directAudioURL(query)
		if urlErr != nil || (info.Type != "playlist" && info.Type != "multi_video") {
			track, _ := info.first()
			if track.URL != "" {
				expires = musicStreamExpiry(track.URL, now)
			}
			if alias := track.sourceURL(key); alias != "" {
				s.put(alias, track, expires)
			}
		}
		s.put(key, info, expires)
	}
	call.info, call.err, call.finished = info, err, true
	close(call.done)
}

// Expire on access/insertion rather than keeping a background expiry timer.
// Expired URLs are never returned, and the total retained set stays bounded.
func (s *musicSources) prune(now time.Time) {
	order := s.order[:0]
	for _, key := range s.order {
		if s.cache[key].expires.After(now) {
			order = append(order, key)
		} else {
			delete(s.cache, key)
		}
	}
	s.order = order
}
func (s *musicSources) put(key string, info *musicMetadata, expires time.Time) {
	if !expires.After(time.Now()) {
		return
	}
	if _, ok := s.cache[key]; !ok {
		s.order = append(s.order, key)
	}
	s.cache[key] = cachedMusic{info: info, expires: expires}
	for len(s.order) > 256 {
		delete(s.cache, s.order[0])
		s.order = s.order[1:]
	}
}
func (s *musicSources) close() {
	s.mu.Lock()
	s.closed = true
	s.cancel()
	clear(s.cache)
	s.order = nil
	s.mu.Unlock()
	s.workers.Wait()
}
