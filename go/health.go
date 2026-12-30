package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"
)

// The marker belongs to this process. A stalled heartbeat expires after
// three missed updates, even if the process is still alive.
func healthy(path string, now time.Time) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	age := now.Sub(info.ModTime())
	return age >= 0 && age < 45*time.Second
}

func updateHealth(path string, ready bool) {
	if path == "" {
		return
	}
	var err error
	if ready {
		now := time.Now()
		err = os.Chtimes(path, now, now)
		if errors.Is(err, os.ErrNotExist) {
			var f *os.File
			f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err == nil {
				err = f.Close()
			}
		}
	} else {
		err = os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
	}
	if err != nil {
		slog.Warn("Could not update gateway health marker", "error", err)
	}
}

func monitorHealth(ctx context.Context, path string, ready func() bool, ticks <-chan time.Time) {
	defer updateHealth(path, false)
	for ctx.Err() == nil {
		updateHealth(path, ready())
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}
