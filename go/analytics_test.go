package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
)

func TestAnalyticsReportsMatchPinnedPython(t *testing.T) {
	b, err := os.ReadFile("testdata/analytics.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Rows     []commandStats
		Commands []string
		Embed    discord.Embed
		Private  bool
	}
	if err = json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tt := range cases {
		var commands []discord.SlashCommandCreate
		for _, name := range tt.Commands {
			commands = append(commands, discord.SlashCommandCreate{Name: name, Description: "Example."})
		}
		got := analyticsEmbed(tt.Rows, 30, commands)
		if !tt.Private || !reflect.DeepEqual(got, tt.Embed) {
			t.Errorf("complete embed differs: got %#v want %#v", got, tt.Embed)
		}
	}
}

func TestAnalyticsRegistrationMatchesPinnedPython(t *testing.T) {
	input, err := os.ReadFile("testdata/analytics-command.json")
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	if err = json.Unmarshal(input, &want); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(analyticsCommand())
	_ = json.Unmarshal(encoded, &got)
	if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(want)) {
		t.Fatalf("got %s want %s", encoded, input)
	}
}

func TestAnalyticsPersistenceRetentionAndConcurrentRecording(t *testing.T) {
	path := filepath.Join(t.TempDir(), "development.sqlite")
	db, err := openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newAnalytics(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := store.record("help", true, now); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if err := store.record("help", false, now); err != nil {
		t.Fatal(err)
	}
	_ = store.record("expired", true, now.AddDate(0, 0, -90))
	_ = store.record("boundary", true, now.AddDate(0, 0, -89))
	if err := store.prune(now); err != nil {
		t.Fatal(err)
	}
	rows, err := store.stats(context.Background(), 90, now)
	if err != nil || len(rows) != 2 {
		t.Fatalf("retention rows=%v err=%v", rows, err)
	}
	for _, row := range rows {
		if row.Name == "help" && (row.Success != 30 || row.Failure != 1) {
			t.Fatalf("lost outcomes: %v", row)
		}
	}
	store.close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err = newAnalytics(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	rows, err = store.stats(context.Background(), 1, now)
	if err != nil || len(rows) != 1 || rows[0].Success != 30 || rows[0].Failure != 1 {
		t.Fatalf("restart rows=%v err=%v", rows, err)
	}
	for _, days := range []int{0, 91} {
		if _, err = store.stats(context.Background(), days, now); err == nil {
			t.Fatal("accepted invalid day range")
		}
	}
}

func TestOutcomeRecordsOnceAndNoUserIdentifiers(t *testing.T) {
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "outcomes.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := newAnalytics(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	outcome := &commandOutcome{store: store, name: "anilist top"}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() { defer wg.Done(); outcome.finish(false) }()
	}
	wg.Wait()
	outcome.finish(true)
	rows, err := store.stats(context.Background(), 1, time.Now())
	if err != nil || len(rows) != 1 || rows[0].Failure != 1 || rows[0].Success != 0 {
		t.Fatalf("duplicate outcome: %v %v", rows, err)
	}
	columns, err := db.Query("PRAGMA table_info(command_analytics)")
	if err != nil {
		t.Fatal(err)
	}
	defer columns.Close()
	names := []string{}
	for columns.Next() {
		var index, notNull, pk int
		var name, kind string
		var defaultValue any
		if err := columns.Scan(&index, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if len(names) != 4 || names[0] != "day" || names[1] != "command_name" || names[2] != "success_count" || names[3] != "failure_count" {
		t.Fatalf("unexpected/private columns: %v", names)
	}
}
