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
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func TestSteamMatchesPinnedPython(t *testing.T) {
	file, err := os.Open("testdata/steam.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var cases struct {
		Command    any
		HTTPErrors []struct {
			Status int
			Text   string
		}
		Resolve []struct {
			Input            string
			Status           int
			Response         map[string]any
			ID, Reason, Help string
		}
		Lobbies []struct {
			Player                     map[string]any
			Linked, Name, Avatar, Text string
			Embed                      *discord.Embed
			Success                    bool
		}
		Escapes []struct{ Input, Want string }
	}
	decoder := json.NewDecoder(file)
	decoder.UseNumber()
	if err = decoder.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	// Registration numbers use the same JSON representation as the AniList corpus.
	commandJSON, _ := json.Marshal(cases.Command)
	var want any
	_ = json.Unmarshal(commandJSON, &want)
	gotJSON, _ := json.Marshal(steamCommand())
	var got any
	_ = json.Unmarshal(gotJSON, &got)
	if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(want)) {
		t.Fatal("Steam registration differs from Python")
	}
	for _, tt := range cases.HTTPErrors {
		if got := steamHTTPError(tt.Status); got != tt.Text {
			t.Fatalf("HTTP %d: %s", tt.Status, got)
		}
	}
	for _, tt := range cases.Escapes {
		if got := escapeNeededMarkdown(tt.Input); got != tt.Want {
			t.Errorf("escape %q: %q want %q", tt.Input, got, tt.Want)
		}
	}
	for _, tt := range cases.Resolve {
		t.Run(tt.Input, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Query().Get("key") != "fixture-key" || r.URL.Query().Get("url_type") != "1" {
					t.Error("Steam request parameters missing")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.Status)
				_ = json.NewEncoder(w).Encode(map[string]any{"response": tt.Response})
			}))
			defer server.Close()
			c := &steamClient{http: server.Client(), baseURL: server.URL, key: "fixture-key"}
			id, reason := c.resolve(t.Context(), tt.Input)
			if id != tt.ID || reason != tt.Reason {
				t.Fatalf("got %q %q want %q %q", id, reason, tt.ID, tt.Reason)
			}
			if id == "" && steamIDHelp(tt.Input, reason) != tt.Help {
				t.Fatal("identifier help differs")
			}
			if tt.ID != "" && strings.Contains(tt.Input, "profiles/") && calls.Load() != 0 {
				t.Fatal("numeric profile should not request API")
			}
		})
	}
	for i, tt := range cases.Lobbies {
		message, success := steamLobbyResult(tt.Player, tt.Linked, tt.Name, tt.Avatar)
		var embed *discord.Embed
		if len(message.Embeds) > 0 {
			embed = &message.Embeds[0]
		}
		if !reflect.DeepEqual(embed, tt.Embed) || message.Content != tt.Text || success != tt.Success {
			got, _ := json.Marshal(message)
			t.Errorf("lobby %d: %s success=%t want text=%q embed=%+v success=%t", i, got, success, tt.Text, tt.Embed, tt.Success)
		}
	}
}

func TestSteamPersistenceAndOptionalIsolation(t *testing.T) {
	if _, err := newSteam(t.Context(), nil, ""); err == nil {
		t.Fatal("missing optional key accepted")
	}
	path := filepath.Join(t.TempDir(), "development.sqlite")
	db, err := openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := newSteam(t.Context(), db, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 1; i <= 20; i++ {
		wg.Go(func() {
			if err := c.save(t.Context(), snowflake.ID(i), "76561198000000000"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c, err = newSteam(t.Context(), db, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		if id, err := c.linked(t.Context(), snowflake.ID(i)); err != nil || id != "76561198000000000" {
			t.Fatal("link lost across restart")
		}
	}
	if err = c.save(t.Context(), 1, "76561198000000001"); err != nil {
		t.Fatal(err)
	}
	if id, _ := c.linked(t.Context(), 1); id != "76561198000000001" {
		t.Fatal("relink failed")
	}
	if id, _ := c.linked(t.Context(), 99); id != "" {
		t.Fatal("invented Steam link")
	}
}

func TestSteamMalformedResponsesAndCancellationHideKey(t *testing.T) {
	for _, tt := range []struct{ kind, contentType, body string }{{"format", "text/html", "<html>no</html>"}, {"unexpected", "application/json", "not-json"}, {"unexpected", "application/json", `{"response":null}`}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tt.contentType)
			fmt.Fprint(w, tt.body)
		}))
		c := &steamClient{http: server.Client(), baseURL: server.URL, key: "fixture-key"}
		_, err := c.request(t.Context(), "/", nil)
		if api, ok := err.(*steamError); !ok || api.kind != tt.kind {
			t.Errorf("wrong error: %v", err)
		}
		server.Close()
		_, err = c.request(t.Context(), "/", nil)
		if err == nil || strings.Contains(err.Error(), "fixture-key") {
			t.Fatal("network error leaked a key")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := &steamClient{http: integrationHTTP, baseURL: "https://example.test", key: "fixture-key"}
	_, err := c.request(ctx, "/", nil)
	if err == nil {
		t.Fatal("cancelled request continued")
	}
	// Python's prefix regexp accepts a valid-looking profile followed by garbage.
	// Do not accept that as a numeric ID without validating the whole identifier.
	if steamProfile.MatchString("https://steamcommunity.com/profiles/76561198000000000garbage") {
		t.Fatal("profile prefix bug copied")
	}
}

func TestSteamLinkAndLobbyThroughEntryPoint(t *testing.T) {
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	steam, err := newSteam(t.Context(), db, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"response":{"players":[{"gameid":"570","lobbysteamid":"123","personaname":"Test"}]}}`)
	}))
	defer provider.Close()
	steam.http, steam.baseURL = provider.Client(), provider.URL
	for _, sub := range []string{"link", "lobby"} {
		var update discord.MessageUpdate
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPatch {
				t.Error("not editing deferred original")
			}
			_ = json.NewDecoder(r.Body).Decode(&update)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"123","channel_id":"42","type":0,"author":{"id":"99"}}`)
		}))
		api := rest.New(rest.NewClient("unused", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
		e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(&bot.Client{Rest: api}, 0, 0)}
		input := fmt.Sprintf(`{"id":"77","application_id":"99","token":"test-only","guild_id":"42","member":{"user":{"id":"7","username":"Test"}},"data":{"type":1,"name":"steam","options":[{"type":1,"name":%q,"options":[{"type":3,"name":"steam_identifier","value":"76561198000000000"}]}]}}`, sub)
		if err = json.Unmarshal([]byte(input), &e.ApplicationCommandInteraction); err != nil {
			t.Fatal(err)
		}
		e.Respond = func(kind discord.InteractionResponseType, value discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			private := false
			if message, ok := value.(discord.MessageCreate); ok {
				private = message.Flags == discord.MessageFlagEphemeral
			}
			if kind != discord.InteractionResponseTypeDeferredCreateMessage || private != (sub == "link") {
				t.Error("Steam visibility differs")
			}
			return nil
		}
		runSteam(t.Context(), e, e.Data.(discord.SlashCommandInteractionData), steam)
		server.Close()
		if sub == "link" && (update.Content == nil || *update.Content != ":white_check_mark: Your Discord account is linked to SteamID: `76561198000000000`.") {
			t.Fatal("link reply differs")
		}
		if sub == "lobby" && (update.Embeds == nil || len(*update.Embeds) != 1 || (*update.Embeds)[0].Title != "Steam Lobby Invite") {
			t.Fatal("missing lobby embed")
		}
	}
}
