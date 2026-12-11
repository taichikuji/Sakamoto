package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func TestLobbySettingsMatchPinnedPython(t *testing.T) {
	input, err := os.ReadFile("testdata/lobby.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Command any
		Config  []struct {
			Name             string
			Existing, Target bool
			Text             string
			Private, Success bool
			Generator        int
		}
	}
	if err = json.Unmarshal(input, &cases); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(lobbyCommand())
	var got any
	_ = json.Unmarshal(payload, &got)
	if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(cases.Command)) {
		t.Fatalf("registration differs: %s", payload)
	}
	for _, tt := range cases.Config {
		t.Run(tt.Name, func(t *testing.T) {
			db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			store, err := newLobbyStore(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			if tt.Existing {
				_, _, _ = store.set(t.Context(), 42, 11, "Generator")
			}
			id := uint64(0)
			if tt.Target {
				id = 11
			}
			text, success, err := store.set(t.Context(), 42, snowflake.ID(id), "Generator")
			if err != nil || text != tt.Text || success != tt.Success || !tt.Private || uint64(store.generator(42)) != uint64(tt.Generator) {
				t.Fatalf("reply/state differs: %q success=%t err=%v", text, success, err)
			}
		})
	}
}
func TestLobbySettingsPersistenceCancellationAndConcurrency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dev.sqlite")
	db, err := openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newLobbyStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = store.set(t.Context(), 42, 11, "Generator")
	db.Close()
	db, err = openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err = newLobbyStore(t.Context(), db)
	if err != nil || store.generator(42) != 11 {
		t.Fatal("generator lost across restart")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, success, err := store.set(ctx, 42, 12, "Other"); success || err == nil || store.generator(42) != 11 {
		t.Fatal("cancelled write changed cache")
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_, _, err := store.set(t.Context(), 42, 11, "Generator")
			if err != nil {
				t.Error(err)
			}
			_ = store.generator(42)
		})
	}
	wg.Wait()
}
func TestLobbySettingsThroughEntryPoint(t *testing.T) {
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := newLobbyStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	var text string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `{"id":"11","guild_id":"42","name":"Generator","type":2}`)
			return
		}
		var update discord.MessageUpdate
		_ = json.NewDecoder(r.Body).Decode(&update)
		text = *update.Content
		fmt.Fprint(w, `{"id":"55","channel_id":"11","type":0,"author":{"id":"3"}}`)
	}))
	defer server.Close()
	api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
	for _, allowed := range []bool{false, true} {
		e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(&bot.Client{Rest: api}, 0, 0)}
		permission := "0"
		if allowed {
			permission = "16"
		}
		input := fmt.Sprintf(`{"application_id":"3","token":"fixture","guild_id":"42","member":{"user":{"id":"7"},"permissions":%q},"data":{"type":1,"name":"lobby","options":[{"type":1,"name":"set","options":[{"type":7,"name":"channel","value":"11"}]}]}}`, permission)
		if err = json.Unmarshal([]byte(input), &e.ApplicationCommandInteraction); err != nil {
			t.Fatal(err)
		}
		e.Respond = func(_ discord.InteractionResponseType, value discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			message := value.(discord.MessageCreate)
			if message.Flags != discord.MessageFlagEphemeral {
				t.Error("not private")
			}
			if !allowed && message.Content != ":x: You need Manage Channels permissions to configure the lobby generator." {
				t.Error("permission reply differs")
			}
			return nil
		}
		runLobbySettings(t.Context(), e, e.Data.(discord.SlashCommandInteractionData), store)
		if !allowed && store.generator(42) != 0 {
			t.Fatal("nonmoderator changed generator")
		}
		if allowed && (text != ":white_check_mark: **Generator** is now the lobby generator." || store.generator(42) != 11) {
			t.Fatal("generator reply/state differs")
		}
	}
}
