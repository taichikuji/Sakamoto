//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

func TestMusicSearchMatchesPinnedPython(t *testing.T) {
	data, err := os.ReadFile("testdata/music-search.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Commands    []any
		Suggestions []struct {
			Query   string
			Data    json.RawMessage
			Choices []discord.AutocompleteChoiceString
		}
		Folds []struct{ Query, Key string }
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	commands := musicCommands()
	for i, command := range fixtures.Commands {
		encoded, _ := json.Marshal(commands[i])
		var got any
		_ = json.Unmarshal(encoded, &got)
		if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(command)) {
			t.Errorf("command differs: %s", encoded)
		}
	}
	for _, fixture := range fixtures.Folds {
		if musicSourceKey(fixture.Query) != fixture.Key {
			t.Errorf("casefold differs for %q", fixture.Query)
		}
	}
	for _, fixture := range fixtures.Suggestions {
		t.Run(fixture.Query, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("q") != strings.TrimSpace(fixture.Query) {
					t.Error("query encoding changed")
				}
				if r.URL.Query().Get("client") != "firefox" || r.URL.Query().Get("ds") != "yt" {
					t.Error("provider options changed")
				}
				_, _ = w.Write(fixture.Data)
			}))
			defer server.Close()
			got := musicSuggestions(t.Context(), server.Client(), server.URL, fixture.Query)
			encoded, _ := json.Marshal(got)
			var choices []discord.AutocompleteChoiceString
			_ = json.Unmarshal(encoded, &choices)
			if !reflect.DeepEqual(choices, fixture.Choices) {
				t.Fatalf("choices=%s expected=%#v", encoded, fixture.Choices)
			}
		})
	}
}

func TestMusicAutocompleteProviderFailureAndCancellation(t *testing.T) {
	for _, status := range []int{200, 429} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); _, _ = w.Write([]byte("invalid")) }))
		if choices := musicSuggestions(t.Context(), server.Client(), server.URL, "jazz"); len(choices) != 0 {
			t.Fatal("invented suggestions on provider failure")
		}
		server.Close()
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if choices := musicSuggestions(ctx, http.DefaultClient, "https://example.test", "jazz"); len(choices) != 0 {
		t.Fatal("cancelled autocomplete returned choices")
	}
}

func TestMusicAutocompleteEntryPointStopsWithService(t *testing.T) {
	requested := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { close(requested); <-r.Context().Done() }))
	defer server.Close()
	sources := newMusicSources(t.Context(), "unused")
	defer sources.close()
	e := &events.AutocompleteInteractionCreate{}
	if err := json.Unmarshal([]byte(`{"guild_id":"42","data":{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"jazz","focused":true}]}}`), &e.AutocompleteInteraction); err != nil {
		t.Fatal(err)
	}
	replied := make(chan struct{}, 1)
	e.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeAutocompleteResult {
			t.Error("wrong interaction result")
		}
		encoded, _ := json.Marshal(data)
		var response struct{ Choices []any }
		_ = json.Unmarshal(encoded, &response)
		if len(response.Choices) != 0 {
			t.Error("shutdown invented suggestions")
		}
		replied <- struct{}{}
		return nil
	}
	sources.autocomplete(e, server.Client(), server.URL)
	select {
	case <-requested:
	case <-time.After(time.Second):
		t.Fatal("provider was never called")
	}
	sources.close()
	select {
	case <-replied:
	default:
		t.Fatal("autocomplete worker was not awaited")
	}
}

func TestMusicAutocompleteTimeoutStillResponds(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	sources := newMusicSources(t.Context(), "unused")
	defer sources.close()
	e := &events.AutocompleteInteractionCreate{}
	if err := json.Unmarshal([]byte(`{"data":{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"jazz","focused":true}]}}`), &e.AutocompleteInteraction); err != nil {
		t.Fatal(err)
	}
	replied := make(chan struct{}, 1)
	e.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeAutocompleteResult {
			t.Error("wrong autocomplete reply type")
		}
		encoded, _ := json.Marshal(data)
		var response struct{ Choices []any }
		_ = json.Unmarshal(encoded, &response)
		if len(response.Choices) != 0 {
			t.Error("timeout invented suggestions")
		}
		replied <- struct{}{}
		return nil
	}
	sources.autocomplete(e, server.Client(), server.URL)
	select {
	case <-replied:
	case <-time.After(2800 * time.Millisecond):
		t.Fatal("provider timeout swallowed interaction response")
	}
}
