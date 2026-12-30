package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGatewayHealth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "health")
	updateHealth(path, true)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	now := info.ModTime()
	if !healthy(path, now) || healthy(path, now.Add(45*time.Second)) || healthy(path, now.Add(-time.Second)) {
		t.Fatal("incorrect health window")
	}
	ctx, cancel := context.WithCancel(t.Context())
	ticks := make(chan time.Time)
	states := make(chan bool)
	done := make(chan struct{})
	go func() { defer close(done); monitorHealth(ctx, path, func() bool { return <-states }, ticks) }()
	for _, ready := range []bool{false, true, false, true} {
		states <- ready
		ticks <- now
		if healthy(path, time.Now()) != ready {
			t.Fatalf("ready=%t", ready)
		}
	}
	cancel()
	select {
	case states <- true:
	case <-done:
	}
	<-done
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale health after close")
	}
}
