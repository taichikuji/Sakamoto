//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestRadioProviderParsingAndSuggestionsMatchPinnedPython(t *testing.T) {
	data, err := os.ReadFile("testdata/radio.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		InputIDs []struct {
			Input  string
			Output *string
		} `json:"input_ids"`
		Hrefs []struct {
			Input  string
			Output *string
		}
		Suggestions struct {
			Query   string
			Payload json.RawMessage
			Choices []discord.AutocompleteChoiceString
		}
		FirstSearch gardenPage `json:"first_search"`
	}
	if err = json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, tt := range fixtures.InputIDs {
		want := ""
		if tt.Output != nil {
			want = *tt.Output
		}
		if got := radioInputID(tt.Input); got != want {
			t.Errorf("input %q: got %q want %q", tt.Input, got, want)
		}
	}
	for _, tt := range fixtures.Hrefs {
		want := ""
		if tt.Output != nil {
			want = *tt.Output
		}
		if got := channelIDFromRadioHref(tt.Input); got != want {
			t.Errorf("href %q: got %q want %q", tt.Input, got, want)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("q") != "radio" {
			t.Errorf("request differs: %s", r.URL)
		}
		_, _ = w.Write(fixtures.Suggestions.Payload)
	}))
	defer server.Close()
	client := &gardenClient{http: server.Client(), api: server.URL}
	got, err := client.suggestions(t.Context(), fixtures.Suggestions.Query)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(got)
	var choices []discord.AutocompleteChoiceString
	_ = json.Unmarshal(encoded, &choices)
	if !reflect.DeepEqual(choices, fixtures.Suggestions.Choices) {
		t.Fatalf("suggestions differ: %s", encoded)
	}
	first, err := client.search(t.Context(), fixtures.Suggestions.Query)
	if err != nil || !reflect.DeepEqual(*first, fixtures.FirstSearch) {
		t.Fatalf("first search result differs: %#v %v", first, err)
	}
}

func TestRadioIDLookupAndSearchFallback(t *testing.T) {
	var lookups, searches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/ara/content/channel/"):
			lookups.Add(1)
			if strings.HasSuffix(r.URL.Path, "/known") {
				fmt.Fprint(w, `{"data":{"title":"Known Station"}}`)
			} else {
				w.WriteHeader(400)
			}
		case r.URL.Path == "/search":
			searches.Add(1)
			fmt.Fprint(w, `{"hits":{"hits":[{"_source":{"page":{"type":"channel","title":"Found Station","url":"/listen/found/found"}}}]}}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	}))
	defer server.Close()
	g := &gardenClient{http: server.Client(), api: server.URL}
	for _, tt := range []struct{ query, id, title string }{{"known", "known", "Known Station"}, {"https://radio.garden/listen/known/known", "known", "Known Station"}, {"BBC", "found", "Found Station"}, {"station words", "found", "Found Station"}} {
		station, err := g.resolve(t.Context(), &tt.query)
		if err != nil || station.ID != tt.id || station.Title != tt.title {
			t.Fatalf("%q: %#v %v", tt.query, station, err)
		}
	}
	if lookups.Load() != 3 || searches.Load() != 2 {
		t.Fatal("wrong direct-ID/search fallback requests")
	}
}

func TestRadioRandomPlacesAreDistinctAndBounded(t *testing.T) {
	for _, transient := range []bool{false, true} {
		t.Run(fmt.Sprint(transient), func(t *testing.T) {
			var calls atomic.Int32
			seen := map[string]bool{}
			var seenMu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/ara/content/places" {
					fmt.Fprint(w, `{"data":{"list":[{"id":"a"},{"id":"b"},{"id":"c"},{"id":"d"},{"id":"e"},{"id":"f"}]}}`)
					return
				}
				seenMu.Lock()
				if seen[r.URL.Path] {
					t.Error("sampled one place twice")
				}
				seen[r.URL.Path] = true
				seenMu.Unlock()
				call := calls.Add(1)
				if transient && call == 1 {
					w.WriteHeader(503)
					return
				}
				if transient {
					fmt.Fprint(w, `{"data":{"content":[{"items":[{"page":{"type":"channel","title":"Random Station","href":"/listen/station/random"}}]}]}}`)
				} else {
					fmt.Fprint(w, `{"data":{"content":[]}}`)
				}
			}))
			defer server.Close()
			g := &gardenClient{http: server.Client(), api: server.URL}
			station, err := g.resolve(t.Context(), nil)
			if transient {
				if err != nil || station.ID != "random" || calls.Load() != 2 {
					t.Fatalf("transient recovery: %#v %v calls=%d", station, err, calls.Load())
				}
			} else if err == nil || err.Error() != "Could not find a random radio station. Try again." || calls.Load() != 5 {
				t.Fatalf("random bound err=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestRadioResolveStreamDoesNotFollowProbeRedirect(t *testing.T) {
	for _, status := range []int{200, 301, 302, 303, 307, 308, 403} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/ara/content/listen/") {
					t.Error("probe followed redirect")
				}
				w.Header().Set("Location", "/audio")
				w.WriteHeader(status)
			}))
			defer server.Close()
			g := &gardenClient{http: server.Client(), api: server.URL}
			stream, err := g.resolveStream(t.Context(), "station")
			if status == 403 {
				if err == nil || err.Error() != "Could not resolve a playable radio stream." {
					t.Fatal(err)
				}
				return
			}
			want := server.URL + "/audio"
			if status == 200 {
				want = g.streamURL("station")
			}
			if err != nil || stream != want {
				t.Fatal(stream, err)
			}
		})
	}
}

func TestRadioProviderFailureIsNotAnInventedNoResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer server.Close()
	g := &gardenClient{http: server.Client(), api: server.URL}
	query := "station words"
	if _, err := g.resolve(t.Context(), &query); err == nil {
		t.Fatal("unavailable provider returned a station")
	} else {
		var provider *gardenProviderError
		if !errors.As(err, &provider) || provider.status != 503 {
			t.Fatal("provider failure disguised as no result", err)
		}
	}
	if choices, err := g.suggestions(t.Context(), "x"); err != nil || len(choices) != 0 {
		t.Fatal("short autocomplete should not call provider")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := g.resolve(ctx, &query); !errors.Is(err, context.Canceled) {
		t.Fatal("provider request ignored cancellation", err)
	}
}
