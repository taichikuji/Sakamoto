package main

import (
	"crypto/sha256"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

func TestGoReadsPythonSchemaWithoutChangingTheRollbackCopy(t *testing.T) {
	schema, err := os.ReadFile("testdata/python-schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pythonPath, goPath := filepath.Join(dir, "python.sqlite"), filepath.Join(dir, "go.sqlite")
	legacy, err := sql.Open("sqlite", pythonPath)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err = legacy.ExecContext(t.Context(), string(schema)); err != nil {
		t.Fatal(err)
	}
	// Synthetic IDs above the floating-point exact range exercise lossless IDs.
	const guild, generator, room, member, bait, logChannel snowflake.ID = 9007199254740993, 9007199254740995, 9007199254740997, 9007199254740999, 9007199254741001, 9007199254741003
	for _, seed := range []struct {
		query string
		args  []any
	}{
		{"INSERT INTO steam_links VALUES (?, '76561198000000000')", []any{member.String()}},
		{"INSERT INTO lobby_generator VALUES (?,?)", []any{guild.String(), generator.String()}},
		{"INSERT INTO lobby_active VALUES (?)", []any{room.String()}},
		{"INSERT INTO honeypot_channels VALUES (?,?)", []any{guild.String(), bait.String()}},
		{"INSERT INTO honeypot_log_channels VALUES (?,?)", []any{guild.String(), logChannel.String()}},
		{"INSERT INTO votekick_bans VALUES (?,?,2000000000.25,NULL)", []any{room.String(), member.String()}},
		{"INSERT INTO command_analytics VALUES (date('now'),'help',7,2)", nil},
		{"INSERT INTO command_analytics VALUES ('2000-01-01','expired',1,0)", nil},
		{"CREATE TABLE unrelated_extension (value TEXT)", nil},
		{"INSERT INTO unrelated_extension VALUES ('retain this unknown data')", nil},
	} {
		if _, err = legacy.ExecContext(t.Context(), seed.query, seed.args...); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate an offline backup, never opening any deployment database.
	if err = snapshotDatabase(t.Context(), pythonPath, goPath); err != nil {
		t.Fatal(err)
	}
	if err = legacy.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(pythonPath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openMigrationDatabase(goPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	steam, err := newSteam(t.Context(), db, "fixture key; no HTTP calls")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := steam.linked(t.Context(), member); err != nil || got != "76561198000000000" {
		t.Fatalf("Steam link %q %v", got, err)
	}
	lobbies, err := newLobbyStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if lobbies.generator(guild) != generator || !lobbies.active[room] || lobbies.control(room) != nil {
		t.Fatal("legacy generator/room lost or missing owner invented")
	}
	honey, err := newHoneypot(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if channel, log := honey.settings(guild); channel != bait || log != logChannel {
		t.Fatal("legacy honeypot configuration lost")
	}
	bans, err := newRejoinBans(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	record := bans.records[[2]snowflake.ID{room, member}]
	if record == nil || record.previous.Valid || record.expires != 2000000000.25 {
		t.Fatal("legacy pending cleanup lost or changed")
	}
	stats, err := newAnalytics(db)
	if err != nil {
		t.Fatal(err)
	}
	defer stats.close()
	rows, err := stats.stats(t.Context(), 90, time.Now())
	if err != nil || len(rows) != 1 || rows[0] != (commandStats{Name: "help", Success: 7, Failure: 2}) {
		t.Fatalf("legacy analytics %v %v", rows, err)
	}
	// Go writes remain readable using the original Python column names/types.
	if err = steam.save(t.Context(), member, "76561198000000001"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = lobbies.set(t.Context(), guild, room, "fixture"); err != nil {
		t.Fatal(err)
	}
	var steamID, generatorID, unknown string
	if err = db.QueryRowContext(t.Context(), "SELECT steam_id FROM steam_links WHERE discord_id=?", member.String()).Scan(&steamID); err != nil || steamID != "76561198000000001" {
		t.Fatal("Python Steam query cannot read Go write", err)
	}
	if err = db.QueryRowContext(t.Context(), "SELECT channel_id FROM lobby_generator WHERE guild_id=?", guild.String()).Scan(&generatorID); err != nil || generatorID != room.String() {
		t.Fatal("Python lobby query cannot read Go write", err)
	}
	if err = db.QueryRowContext(t.Context(), "SELECT value FROM unrelated_extension").Scan(&unknown); err != nil || unknown != "retain this unknown data" {
		t.Fatal("unknown legacy data changed", err)
	}
	after, err := os.ReadFile(pythonPath)
	if err != nil || sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("rollback database changed", err)
	}
}

func TestSnapshotIncludesWALAndRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "python #1?.sqlite"), filepath.Join(dir, "data", "go.sqlite")
	if err := snapshotDatabase(t.Context(), src, dst); err == nil {
		t.Fatal("missing input accepted")
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("missing input created")
	}
	uri := url.URL{Scheme: "file", Path: src}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE lobby_active(channel_id INTEGER PRIMARY KEY); INSERT INTO lobby_active VALUES (42)"); err != nil {
		t.Fatal(err)
	}
	if err = snapshotDatabase(t.Context(), src, dst); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DELETE FROM lobby_active"); err != nil {
		t.Fatal(err)
	}
	if err = snapshotDatabase(t.Context(), src, dst); !os.IsExist(err) {
		t.Fatalf("overwrite guard: %v", err)
	}
	copyDB, err := sql.Open("sqlite", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var id int
	if err = copyDB.QueryRow("SELECT channel_id FROM lobby_active").Scan(&id); err != nil || id != 42 {
		t.Fatalf("snapshot: %d %v", id, err)
	}
}
