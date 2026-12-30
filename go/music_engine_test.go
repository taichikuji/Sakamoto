//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

type countedMusicConn struct {
	*testToneConn
	opens, closes atomic.Int32
}

func (c *countedMusicConn) Open(ctx context.Context, channel snowflake.ID, mute, deaf bool) error {
	c.opens.Add(1)
	return c.testToneConn.Open(ctx, channel, mute, deaf)
}
func (c *countedMusicConn) Close(ctx context.Context) { c.closes.Add(1); c.testToneConn.Close(ctx) }

func musicEngineFixture(t *testing.T) (*musicPlayback, *countedMusicConn, string) {
	t.Helper()
	wav, err := os.ReadFile("test-chime.wav")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(wav) }))
	t.Cleanup(server.Close)
	metadata, _ := json.Marshal(musicMetadata{URL: server.URL, Extractor: "Generic", Codec: "aac"})
	binary, _ := extractorFixture(t, fmt.Sprintf("printf '%%s' '%s'\n", metadata))
	sources := newMusicSources(t.Context(), binary)
	t.Cleanup(sources.close)
	m := newMusicPlayback(t.Context(), &voiceTestSession{}, sources)
	m.http = server.Client()
	t.Cleanup(func() { m.slot.stop(43); m.slot.wait() })
	return m, &countedMusicConn{testToneConn: &testToneConn{ready: true}}, server.URL
}

func waitMusicStarted(t *testing.T, track *musicTrack) {
	t.Helper()
	select {
	case ok := <-track.started:
		if !ok {
			t.Fatal("track failed to start")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("track never started")
	}
}

func TestMusicQueueKeepsOneConnectionAndRefreshesCodecTogether(t *testing.T) {
	m, conn, url := musicEngineFixture(t)
	r, err := m.reserve(42, 43, func() voice.Conn { return conn })
	if err != "" {
		t.Fatal(err)
	}
	r.activate()
	<-r.ready
	first := &musicTrack{Source: "https://page.test/a", Title: "First", Duration: "1:00", stream: url}
	if queued, err := r.enqueue(first, nil); queued || err != "" {
		t.Fatal(queued, err)
	}
	// This queued entry initially claims copy eligibility, but refreshing its
	// source returns WAV/AAC metadata. Keeping the old flag would fail FFmpeg.
	second := &musicTrack{Source: "https://page.test/b", Title: "Second", Duration: "1:00", stream: url, copyOpus: true}
	announced := make(chan string, 1)
	if queued, err := r.enqueue(second, func(_ context.Context, track *musicTrack) { announced <- track.Title }); !queued || err != "" {
		t.Fatal(queued, err)
	}
	r.finishRequest()
	waitMusicStarted(t, first)
	select {
	case name := <-announced:
		if name != "Second" {
			t.Fatal(name)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("queued track did not start")
	}
	select {
	case <-r.done:
	case <-time.After(4 * time.Second):
		t.Fatal("empty queue did not disconnect")
	}
	if conn.opens.Load() != 1 || conn.closes.Load() != 1 || !conn.closed || m.currentRun() != nil {
		t.Fatalf("opens=%d closes=%d active=%v", conn.opens.Load(), conn.closes.Load(), m.currentRun() != nil)
	}
	if current, queued, _ := r.snapshot(); current != nil || len(queued) != 0 {
		t.Fatal("completed session retained tracks")
	}
}

func TestMusicPendingRequestRetainsConnectionUntilItFinishes(t *testing.T) {
	m, conn, _ := musicEngineFixture(t)
	r, err := m.reserve(42, 43, func() voice.Conn { return conn })
	if err != "" {
		t.Fatal(err)
	}
	r.activate()
	<-r.ready
	other, err := m.reserve(42, 43, func() voice.Conn { t.Error("created a duplicate connection"); return nil })
	if err != "" || other != r {
		t.Fatal(err)
	}
	r.finishRequest()
	select {
	case <-r.done:
		t.Fatal("disconnected with a pending request")
	default:
	}
	r.finishRequest()
	select {
	case <-r.done:
	case <-time.After(time.Second):
		t.Fatal("idle pending session did not finish")
	}
	if conn.opens.Load() != 1 || conn.closes.Load() != 1 {
		t.Fatal("connection ownership differs")
	}
}

func TestMusicOwnerCleanupRacesMovesWithoutCancellingReplacement(t *testing.T) {
	var slot voiceTestSession
	for range 30 {
		play, ok := slot.begin(t.Context(), 43)
		if !ok {
			t.Fatal("could not reserve")
		}
		_, done := slot.current()
		var jobs sync.WaitGroup
		jobs.Go(func() {
			for range 50 {
				slot.moveIfCurrent(43, 45, done)
				slot.moveIfCurrent(45, 43, done)
			}
		})
		jobs.Go(func() { slot.cancelIfCurrent(done) })
		jobs.Wait()
		if play.Err() == nil {
			t.Fatal("channel move prevented owner cleanup")
		}
		slot.end(play)
		replacement, _ := slot.begin(t.Context(), 43)
		if slot.cancelIfCurrent(done) || slot.moveIfCurrent(43, 45, done) || replacement.Err() != nil {
			t.Fatal("stale owner affected replacement")
		}
		slot.end(replacement)
	}
}

func TestMusicConcurrentEnqueueCapsAtFifty(t *testing.T) {
	r := &musicRun{ctx: t.Context(), current: &musicTrack{Title: "Current"}, wake: make(chan struct{}, 1)}
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			queued, err := r.enqueue(&musicTrack{Title: fmt.Sprint(i), Duration: "1:00"}, nil)
			if err == "" && queued {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	_, queued, _ := r.snapshot()
	if accepted.Load() != 50 || len(queued) != 50 {
		t.Fatalf("accepted=%d queued=%d", accepted.Load(), len(queued))
	}
}

func TestMusicSkipPauseAndShuffleState(t *testing.T) {
	play, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := &musicRun{ctx: t.Context(), current: &musicTrack{Title: "Current"}, playing: true, trackCancel: cancel, changed: make(chan struct{}), wake: make(chan struct{}, 1), queue: []*musicTrack{{Title: "First"}, {Title: "Second"}, {Title: "Third"}}}
	if !r.togglePause() {
		t.Fatal("pause rejected")
	}
	if _, _, paused := r.snapshot(); !paused {
		t.Fatal("pause not visible")
	}
	if !r.togglePause() || !r.shuffle() {
		t.Fatal("resume/shuffle rejected")
	}
	_, queued, _ := r.snapshot()
	titles := []string{queued[0].Title, queued[1].Title, queued[2].Title}
	slices.Sort(titles)
	if !slices.Equal(titles, []string{"First", "Second", "Third"}) {
		t.Fatal("shuffle lost tracks")
	}
	if err := r.skip(5); err != ":x: You can skip up to 4 tracks, including the current one." || play.Err() != nil {
		t.Fatal("invalid skip changed playback", err)
	}
	if err := r.skip(3); err != "" || play.Err() == nil {
		t.Fatal("valid skip did not interrupt", err)
	}
	if _, queued, _ := r.snapshot(); len(queued) != 1 {
		t.Fatal("multi-skip removed wrong number of queued tracks")
	}
}

func TestMusicPausedSenderStopsAndOldRunCannotStopReplacement(t *testing.T) {
	m, conn, _ := musicEngineFixture(t)
	r, err := m.reserve(42, 43, func() voice.Conn { return conn })
	if err != "" {
		t.Fatal(err)
	}
	r.activate()
	<-r.ready
	r.mu.Lock()
	r.playing, r.paused = true, true
	r.mu.Unlock()
	blocked := make(chan error, 1)
	go func() { blocked <- r.beforeFrame(r.ctx, conn) }()
	m.slot.stop(43)
	r.finishRequest()
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("paused sender ignored cancellation")
	}
	<-r.done
	newConn := &countedMusicConn{testToneConn: &testToneConn{ready: true}}
	next, err := m.reserve(42, 43, func() voice.Conn { return newConn })
	if err != "" {
		t.Fatal(err)
	}
	next.activate()
	if m.slot.stopIfCurrent(43, r.done) || next.ctx.Err() != nil {
		t.Fatal("old stop affected replacement")
	}
	if r.togglePause() || r.shuffle() {
		t.Fatal("retired run accepted control")
	}
	next.finishRequest()
	<-next.done
}

func TestMusicSkipCancelsTrackAnnouncementBeforeNext(t *testing.T) {
	m, conn, url := musicEngineFixture(t)
	r, err := m.reserve(42, 43, func() voice.Conn { return conn })
	if err != "" {
		t.Fatal(err)
	}
	r.activate()
	<-r.ready
	first := &musicTrack{Source: "https://page.test/a", Title: "First", Duration: "1:00", stream: url}
	if _, err := r.enqueue(first, nil); err != "" {
		t.Fatal(err)
	}
	started := make(chan struct{})
	cancelled := make(chan struct{})
	advanced := make(chan struct{})
	announce := func(ctx context.Context, track *musicTrack) {
		if track.Title == "Second" {
			close(started)
			<-ctx.Done()
			close(cancelled)
		} else {
			close(advanced)
		}
	}
	for _, title := range []string{"Second", "Third"} {
		if queued, err := r.enqueue(&musicTrack{Source: "https://page.test/" + title, Title: title, Duration: "1:00"}, announce); !queued || err != "" {
			t.Fatal(queued, err)
		}
	}
	r.finishRequest()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("second announcement never started")
	}
	if err := r.skip(1); err != "" {
		t.Fatal(err)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("skip left an old announcement alive")
	}
	select {
	case <-advanced:
	case <-time.After(time.Second):
		t.Fatal("cancelled announcement blocked the next track")
	}
}
