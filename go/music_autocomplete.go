//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

const musicSuggestURL = "https://suggestqueries.google.com/complete/search"

func musicSuggestions(ctx context.Context, client *http.Client, endpoint, current string) []discord.AutocompleteChoice {
	choices := []discord.AutocompleteChoice{}
	query := strings.TrimSpace(current)
	if utf8.RuneCountInString(query) < 2 {
		return choices
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return choices
	}
	params := u.Query()
	params.Set("client", "firefox")
	params.Set("ds", "yt")
	params.Set("q", query)
	u.RawQuery = params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return choices
	}
	res, err := client.Do(req)
	if err != nil {
		return choices
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return choices
	}
	var data []json.RawMessage
	if json.NewDecoder(io.LimitReader(res.Body, 128<<10)).Decode(&data) != nil || len(data) < 2 {
		return choices
	}
	var suggestions []string
	if json.Unmarshal(data[1], &suggestions) != nil {
		return choices
	}
	for i, suggestion := range suggestions {
		if i == 5 {
			break
		}
		name := cutRunes(suggestion, 100)
		choices = append(choices, discord.AutocompleteChoiceString{Name: name, Value: name})
	}
	return choices
}

func (s *musicSources) autocomplete(e *events.AutocompleteInteractionCreate, client *http.Client, endpoint string) {
	s.mu.Lock()
	if s.closed || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.workers.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.workers.Done()
		work, cancel := context.WithTimeout(s.ctx, 2*time.Second)
		choices := musicSuggestions(work, client, endpoint, e.Data.String("query"))
		cancel()
		// A provider timeout must still get an empty autocomplete response.
		reply, stop := context.WithTimeout(s.ctx, 500*time.Millisecond)
		defer stop()
		_ = e.AutocompleteResult(choices, rest.WithCtx(reply))
	}()
}
