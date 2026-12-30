package main

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Development has its own file/Compose volume. Never open Python's production DB by default.
func openMigrationDatabase(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err = db.ExecContext(ctx, "PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL;"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Snapshot the original database, including committed WAL pages. Publish the
// checked copy only if the destination does not exist. Keep rollback independent.
func snapshotDatabase(ctx context.Context, source, destination string) error {
	path, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var tables int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('command_analytics','steam_links','lobby_generator','lobby_active','honeypot_channels','honeypot_log_channels','votekick_bans')").Scan(&tables); err != nil {
		return err
	}
	if tables == 0 {
		return errors.New("source has no Sakamoto tables")
	}
	dir := filepath.Dir(destination)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".sakamoto-*.sqlite")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Close(); err != nil {
		return err
	}
	if _, err = db.ExecContext(ctx, "VACUUM INTO ?", f.Name()); err != nil {
		return err
	}
	copyPath, err := filepath.Abs(f.Name())
	if err != nil {
		return err
	}
	uri.Path = copyPath
	snapshot, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer snapshot.Close()
	var result string
	if err = snapshot.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New("SQLite snapshot integrity check failed")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return os.Link(f.Name(), destination)
}
