//go:build voicesmoke

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

// Each guild shares one admission slot with the optional local
// voice probe. A run owns its connection until its queue and requests finish.
type musicPlayback struct {
	ctx     context.Context
	cancel  context.CancelFunc
	slot    *voiceTestSession
	sources *musicSources
	http    *http.Client
	mu      sync.Mutex
	active  *musicRun
	newConn func(*bot.Client, snowflake.ID) voice.Conn
	jobs    sync.WaitGroup
	closed  bool
	views   map[string]*musicView
	garden  *gardenClient
}

type musicRun struct {
	guild                    snowflake.ID
	owner                    *musicPlayback
	ctx                      context.Context
	channel                  snowflake.ID
	done                     <-chan struct{}
	ready                    chan struct{}
	connectErr               error
	start                    chan struct{}
	startOnce                sync.Once
	mu                       sync.Mutex
	current                  *musicTrack
	queue                    []*musicTrack
	pending                  int
	jobs                     sync.WaitGroup
	closing, playing, paused bool
	trackCancel              context.CancelFunc
	changed                  chan struct{}
	wake                     chan struct{}
	announce                 func(context.Context, *musicTrack)
}

func newMusicPlayback(ctx context.Context, slot *voiceTestSession, sources *musicSources) *musicPlayback {
	ctx, cancel := context.WithCancel(ctx)
	return &musicPlayback{ctx: ctx, cancel: cancel, slot: slot, sources: sources, http: streamHTTPClient(), views: make(map[string]*musicView), garden: &gardenClient{http: integrationHTTP, api: radioGardenAPI}, newConn: func(client *bot.Client, guild snowflake.ID) voice.Conn { return client.VoiceManager.CreateConn(guild) }}
}

func (m *musicPlayback) work(fn func()) bool {
	m.mu.Lock()
	if m.closed || m.ctx.Err() != nil {
		m.mu.Unlock()
		return false
	}
	m.jobs.Add(1)
	m.mu.Unlock()
	go func() { defer m.jobs.Done(); fn() }()
	return true
}

func (m *musicPlayback) reserve(guild, channel snowflake.ID, connection func() voice.Conn) (*musicRun, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.ctx.Err() != nil {
		return nil, ":x: The voice session ended. Try the command again."
	}
	r := m.active
	if r == nil {
		play, ok := m.slot.begin(m.ctx, channel)
		if !ok {
			active, _ := m.slot.current()
			if active != channel {
				return nil, ":x: I am already playing in another voice channel."
			}
			return nil, "A local voice test is already running. Stop it first."
		}
		_, done := m.slot.current()
		r = &musicRun{guild: guild, owner: m, ctx: play, channel: channel, done: done, ready: make(chan struct{}), start: make(chan struct{}), changed: make(chan struct{}), wake: make(chan struct{}, 1)}
		m.active = r
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.voiceChannel() != channel {
		return nil, ":x: I am already playing in another voice channel."
	}
	if r.closing || r.ctx.Err() != nil {
		return nil, ":x: The voice session ended. Try the command again."
	}
	if len(r.queue) >= 50 {
		return nil, ":x: Queue is full (50 items)."
	}
	r.pending++
	r.jobs.Add(1)
	if r.pending == 1 && r.current == nil && len(r.queue) == 0 {
		// Only the first reservation creates a worker. Later requests reuse it.
		r.startOnce.Do(func() { go r.run(connection) })
	}
	return r, ""
}

func (r *musicRun) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// channel is the immutable join destination. The admission slot follows actual
// Discord moves, with the run identity preventing access to a replacement.
func (r *musicRun) voiceChannel() snowflake.ID {
	channel, done := r.owner.slot.current()
	if done != r.done {
		return 0
	}
	return channel
}
func (r *musicRun) finishRequest() {
	r.mu.Lock()
	r.pending--
	unstarted := false
	select {
	case <-r.start:
	default:
		unstarted = r.pending == 0 && r.current == nil && len(r.queue) == 0
	}
	r.mu.Unlock()
	if unstarted {
		r.owner.slot.cancelIfCurrent(r.done)
	}
	r.signal()
	r.jobs.Done()
}
func (r *musicRun) activate() {
	// Close exactly once, including a failed initial acknowledgement.
	r.mu.Lock()
	select {
	case <-r.start:
	default:
		close(r.start)
	}
	r.mu.Unlock()
}

func (r *musicRun) enqueue(track *musicTrack, announce func(context.Context, *musicTrack)) (bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing || r.ctx.Err() != nil {
		return false, ":x: The voice session ended. Try the command again."
	}
	queued := r.current != nil || len(r.queue) > 0
	if queued {
		if len(r.queue) >= 50 {
			return false, ":x: Queue is full (50 items)."
		}
		if track.Duration != "LIVE" {
			track.stream = ""
		}
		r.queue = append(r.queue, track)
	} else {
		track.started = make(chan bool, 1)
		r.current = track
	}
	r.announce = announce
	r.signal()
	return queued, ""
}

func (m *musicPlayback) currentRun() *musicRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (r *musicRun) enqueuePlaylist(tracks []*musicTrack, announce func(context.Context, *musicTrack)) (*playlistStart, int, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing || r.ctx.Err() != nil {
		return nil, 0, ":x: The voice session ended. Try the command again."
	}
	slots := 50 - len(r.queue)
	if slots <= 0 {
		return nil, 0, ":x: Queue is full (50 items)."
	}
	if len(tracks) > slots {
		tracks = tracks[:slots]
	}
	if len(tracks) == 0 {
		return nil, 0, ":x: The playlist contains no playable tracks."
	}
	for _, track := range tracks {
		track.stream = ""
	}
	count := len(tracks)
	var start *playlistStart
	if r.current == nil && len(r.queue) == 0 {
		start = &playlistStart{result: make(chan playlistResult, 1), remaining: count}
		for _, track := range tracks {
			track.playlist = start
		}
		r.current = tracks[0]
		tracks = tracks[1:]
	}
	r.queue = append(r.queue, tracks...)
	r.announce = announce
	r.signal()
	return start, count, ""
}
func (r *musicRun) snapshot() (*musicTrack, []*musicTrack, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return nil, nil, false
	}
	return r.current, slices.Clone(r.queue), r.paused
}

func (r *musicRun) skip(amount int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.playing || r.trackCancel == nil || r.ctx.Err() != nil {
		return ":x: Nothing is currently playing."
	}
	if amount < 1 || amount > len(r.queue)+1 {
		return fmt.Sprintf(":x: You can skip up to %d tracks, including the current one.", len(r.queue)+1)
	}
	clear(r.queue[:amount-1])
	r.queue = r.queue[amount-1:]
	r.trackCancel()
	return ""
}
func (r *musicRun) togglePause() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.playing || r.ctx.Err() != nil {
		return false
	}
	r.paused = !r.paused
	close(r.changed)
	r.changed = make(chan struct{})
	return true
}
func (r *musicRun) shuffle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queue) == 0 || r.ctx.Err() != nil {
		return false
	}
	rand.Shuffle(len(r.queue), func(i, j int) { r.queue[i], r.queue[j] = r.queue[j], r.queue[i] })
	return true
}

func (r *musicRun) beforeFrame(ctx context.Context, conn voice.Conn) error {
	for {
		r.mu.Lock()
		paused, changed := r.paused, r.changed
		r.mu.Unlock()
		if !paused {
			return ctx.Err()
		}
		pause, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := conn.SetSpeaking(pause, 0)
		cancel()
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
		resume, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = conn.SetSpeaking(resume, voice.SpeakingFlagMicrophone)
		cancel()
		if err != nil {
			return err
		}
	}
}

func (r *musicRun) run(connection func() voice.Conn) {
	var conn voice.Conn
	defer func() {
		r.mu.Lock()
		r.closing = true
		r.mu.Unlock()
		r.owner.slot.cancelIfCurrent(r.done)
		r.jobs.Wait()
		if conn != nil {
			leave, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			conn.Close(leave)
			cancel()
		}
		r.mu.Lock()
		r.current = nil
		clear(r.queue)
		r.queue = nil
		r.announce = nil
		r.mu.Unlock()
		r.owner.mu.Lock()
		if r.owner.active == r {
			r.owner.active = nil
		}
		r.owner.slot.end(r.ctx)
		r.owner.mu.Unlock()
	}()
	select {
	case <-r.start:
	case <-r.ctx.Done():
	}
	if r.ctx.Err() == nil {
		conn = connection()
		if conn == nil {
			r.connectErr = errors.New("voice connection unavailable")
		} else {
			r.connectErr = openVoiceFrames(r.ctx, conn, r.channel)
		}
	} else {
		r.connectErr = r.ctx.Err()
	}
	close(r.ready)
	if r.connectErr != nil {
		return
	}
	for {
		r.mu.Lock()
		if r.ctx.Err() != nil {
			r.mu.Unlock()
			return
		}
		if r.current == nil && len(r.queue) > 0 {
			r.current = r.queue[0]
			r.queue[0] = nil
			r.queue = r.queue[1:]
		}
		track := r.current
		if track == nil {
			if r.pending == 0 {
				r.closing = true
				r.mu.Unlock()
				return
			}
			r.mu.Unlock()
			select {
			case <-r.wake:
			case <-r.ctx.Done():
			}
			continue
		}
		play, cancel := context.WithCancel(r.ctx)
		r.trackCancel = cancel
		r.playing, r.paused = false, false
		close(r.changed)
		r.changed = make(chan struct{})
		r.mu.Unlock()
		transition := time.Now()
		stream, copyOpus := track.stream, track.copyOpus
		var err error
		if stream == "" {
			var info *musicMetadata
			info, err = r.owner.sources.resolve(play, track.Source)
			if err == nil {
				var metadata *musicMetadata
				metadata, err = info.first()
				if err == nil {
					stream, copyOpus = metadata.URL, metadata.copyOpus()
				}
			}
		}
		started := false
		var announcement sync.WaitGroup
		if err == nil {
			err = streamAudioFrames(play, r.owner.http, stream, copyOpus, track.Duration == "LIVE", func(ctx context.Context, next func() ([]byte, error)) error {
				return sendVoiceFrames(ctx, conn, next, func() {
					r.mu.Lock()
					if play.Err() != nil {
						r.mu.Unlock()
						return
					}
					r.playing = true
					announce := r.announce
					r.mu.Unlock()
					started = true
					if group := track.playlist; group != nil && !group.reported {
						group.reported = true
						group.result <- playlistResult{track: track, queued: group.remaining - 1}
					} else if track.started != nil {
						track.started <- true
					} else if announce != nil {
						slog.Info("queue_transition_started", "guild", r.guild, "elapsed_ms", time.Since(transition).Milliseconds())
						announcement.Add(1)
						go func() { defer announcement.Done(); announce(play, track) }()
					}
				}, func(ctx context.Context) error { return r.beforeFrame(ctx, conn) })
			})
		}
		cancel()
		announcement.Wait()
		if !started && track.started != nil {
			track.started <- false
		}
		if group := track.playlist; !started && group != nil && !group.reported {
			group.remaining--
			if group.remaining == 0 {
				group.reported = true
				group.result <- playlistResult{}
			}
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("Music track ended with an error", "error", err)
		}
		r.mu.Lock()
		if r.current == track {
			r.current = nil
			r.trackCancel = nil
			r.playing, r.paused = false, false
		}
		r.mu.Unlock()
	}
}
