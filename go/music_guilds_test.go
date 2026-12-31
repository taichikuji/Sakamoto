//go:build voicesmoke

package main

import (
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

func TestGuildPlayersIsolateAudioAndCleanup(t *testing.T) {
	p := &guildPlayers{ctx: t.Context(), sources: newMusicSources(t.Context(), "yt-dlp"), players: make(map[snowflake.ID]*musicPlayback)}
	a, b := p.get(42, true), p.get(43, true)
	if a == b || a != p.get(42, true) || a.slot == b.slot || p.get(44, false) != nil {
		t.Fatal("incorrect guild routing")
	}
	first, ok := a.slot.begin(a.ctx, 100)
	if !ok {
		t.Fatal("first join")
	}
	second, ok := b.slot.begin(b.ctx, 200)
	if !ok {
		t.Fatal("second join")
	}
	p.leave(42)
	select {
	case <-first.Done():
	case <-time.After(time.Second):
		t.Fatal("leave failed")
	}
	if p.get(42, false) != nil || second.Err() != nil {
		t.Fatal("leave crossed guild boundary")
	}
	if p.get(42, true) != nil {
		t.Error("replacement acquired a guild still draining its old connection")
	}
	a.slot.end(first)
	p.leaving.Wait()
	if run, _ := a.reserve(42, 100, nil); run != nil {
		t.Fatal("closed player accepted stale request")
	}
	next := p.get(42, true)
	if next == a || next.slot.stop(100) {
		t.Fatal("stale playback")
	}
	b.slot.end(second)
	p.close()
	if p.get(42, true) != nil || b.ctx.Err() == nil || next.ctx.Err() == nil {
		t.Fatal("shutdown leaked a player")
	}
}
