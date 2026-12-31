//go:build voicesmoke

package main

import (
	"context"
	"sync"

	"github.com/disgoorg/snowflake/v2"
)

// Music, radio and the optional local probe share one slot per guild.
type guildPlayers struct {
	ctx     context.Context
	sources *musicSources
	mu      sync.Mutex
	players map[snowflake.ID]*musicPlayback
	leaving sync.WaitGroup
}

func (p *guildPlayers) get(id snowflake.ID, create bool) *musicPlayback {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.players[id]
	if m == nil && create && id != 0 && p.players != nil && p.ctx.Err() == nil {
		m = newMusicPlayback(p.ctx, &voiceTestSession{}, p.sources)
		p.players[id] = m
	}
	return m
}

func closePlayer(m *musicPlayback) {
	m.close()
	m.slot.wait()
}

func (p *guildPlayers) leave(id snowflake.ID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if m := p.players[id]; m != nil {
		delete(p.players, id)
		m.cancel()
		p.leaving.Go(func() { closePlayer(m) })
	}
}

func (p *guildPlayers) close() {
	p.mu.Lock()
	players := p.players
	p.players = nil
	p.mu.Unlock()
	for _, m := range players {
		closePlayer(m)
	}
	p.leaving.Wait()
	p.sources.close()
}
