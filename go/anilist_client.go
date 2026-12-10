package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/cases"
)

var integrationHTTP = &http.Client{Timeout: 15 * time.Second}

type aniResult map[string]any
type aniError struct {
	status  int
	message string
}

func (e *aniError) Error() string  { return e.message }
func aniNormalize(s string) string { return strings.Join(strings.Fields(cases.Fold().String(s)), " ") }

type aniCacheEntry struct {
	expires time.Time
	results []aniResult
}
type anilistClient struct {
	http             *http.Client
	endpoint         string
	mu               sync.Mutex
	autocompleteGate chan struct{}
	cache            map[string]aniCacheEntry
	order            []string
	gate             chan struct{}
	now              func() time.Time
}

func newAniList(client *http.Client, endpoint string) *anilistClient {
	return &anilistClient{http: client, endpoint: endpoint, cache: make(map[string]aniCacheEntry), gate: make(chan struct{}, 1), autocompleteGate: make(chan struct{}, 1), now: time.Now}
}
func (c *anilistClient) put(key string, results []aniResult, expiry time.Time) {
	// The caller holds mu; returned result maps are immutable cache values.
	var order []string
	for _, k := range c.order {
		entry := c.cache[k]
		if k == key || !entry.expires.After(c.now()) {
			delete(c.cache, k)
		} else {
			order = append(order, k)
		}
	}
	for len(order) >= 256 {
		delete(c.cache, order[0])
		order = order[1:]
	}
	c.order = append(order, key)
	c.cache[key] = aniCacheEntry{expires: expiry, results: results}
}
func (c *anilistClient) cached(key string) (aniCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.cache[key]
	return entry, ok && entry.expires.After(c.now())
}

func (c *anilistClient) request(ctx context.Context, query string, variables map[string]any, field string) ([]aniResult, error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return nil, err
	}
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(work, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, &aniError{message: "Could not reach AniList."}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, &aniError{status: res.StatusCode, message: fmt.Sprintf("AniList returned HTTP %d.", res.StatusCode)}
	}
	content, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(content) > 2<<20 {
		return nil, &aniError{message: "AniList returned invalid JSON."}
	}
	var payload map[string]any
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	if decoder.Decode(&payload) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, &aniError{message: "AniList returned invalid JSON."}
	}
	errorsValue := payload["errors"]
	hasErrors := errorsValue != nil
	switch v := errorsValue.(type) {
	case []any:
		hasErrors = len(v) > 0
	case map[string]any:
		hasErrors = len(v) > 0
	case string:
		hasErrors = v != ""
	case bool:
		hasErrors = v
	case json.Number:
		hasErrors = v != "0"
	}
	if payload == nil || hasErrors {
		return nil, &aniError{message: "AniList rejected the search."}
	}
	data, _ := payload["data"].(map[string]any)
	page, _ := data["Page"].(map[string]any)
	values, ok := page[field].([]any)
	if !ok {
		return nil, &aniError{message: "AniList returned an unexpected response."}
	}
	results := make([]aniResult, 0, len(values))
	for _, value := range values {
		entry, ok := value.(map[string]any)
		if !ok {
			return nil, &aniError{message: "AniList returned an unexpected response."}
		}
		results = append(results, aniResult(entry))
	}
	return results, nil
}
func (c *anilistClient) fetch(ctx context.Context, key string, ttl time.Duration, load func() ([]aniResult, error)) ([]aniResult, bool, error) {
	if entry, ok := c.cached(key); ok {
		return entry.results, true, nil
	}
	select {
	case c.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	defer func() { <-c.gate }()
	if entry, ok := c.cached(key); ok {
		return entry.results, true, nil
	}
	results, err := load()
	if err != nil {
		return nil, false, err
	}
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	c.mu.Lock()
	c.put(key, results, c.now().Add(ttl))
	c.mu.Unlock()
	return results, false, nil
}
func (c *anilistClient) search(ctx context.Context, query, kind string) ([]aniResult, bool, error) {
	key := kind + ":" + aniNormalize(query)
	return c.fetch(ctx, key, 7*24*time.Hour, func() ([]aniResult, error) {
		variables := map[string]any{"search": query, "perPage": 5}
		document, field := aniMediaSearch, "media"
		switch kind {
		case "ANIME", "MANGA":
			variables["type"] = kind
		case "CHARACTER":
			document, field = aniCharacterSearch, "characters"
		case "USER":
			document, field = aniUserSearch, "users"
		default:
			return nil, fmt.Errorf("invalid search type")
		}
		return c.request(ctx, document, variables, field)
	})
}
func (c *anilistClient) top(ctx context.Context, kind string, year int, genre, season, format string) ([]aniResult, bool, error) {
	genre = strings.Join(strings.Fields(genre), " ")
	if year == 0 && season != "" {
		year = c.now().UTC().Year()
	}
	key := fmt.Sprintf("TOP_%s:%d:%s:%s:%s", kind, year, aniNormalize(genre), season, format)
	return c.fetch(ctx, key, 6*time.Hour, func() ([]aniResult, error) {
		v := map[string]any{"type": kind, "perPage": 10}
		if year != 0 {
			v["yearStart"] = year * 10000
			v["yearEnd"] = (year + 1) * 10000
		}
		if genre != "" {
			v["genre"] = genre
		}
		if season != "" {
			v["season"] = season
		}
		if format != "" {
			v["format"] = format
		}
		return c.request(ctx, aniTopQuery, v, "media")
	})
}

func aniNames(result aniResult, kind string) []string {
	if kind == "USER" {
		if name, ok := result["name"].(string); ok && name != "" {
			return []string{strings.TrimSpace(name)}
		}
		return nil
	}
	key, fields := "title", []string{"romaji", "english", "native"}
	if kind == "CHARACTER" {
		key, fields = "name", []string{"full", "native"}
	}
	names, _ := result[key].(map[string]any)
	var found []string
	for _, field := range fields {
		if name, ok := names[field].(string); ok && name != "" {
			found = append(found, strings.TrimSpace(name))
		}
	}
	return found
}

type aniChoice struct {
	name   string
	result aniResult
}

func (c *anilistClient) autocomplete(ctx context.Context, query, kind string) ([]aniChoice, error) {
	query = strings.TrimSpace(query)
	if len([]rune(query)) < 3 {
		return nil, nil
	}
	select {
	case c.autocompleteGate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.autocompleteGate }()
	normalized := aniNormalize(query)
	prefix := ""
	var results []aniResult
	var expiry time.Time
	c.mu.Lock()
	for key, entry := range c.cache {
		parts := strings.SplitN(key, ":", 2)
		if len(parts) == 2 && parts[0] == kind && entry.expires.After(c.now()) && strings.HasPrefix(normalized, parts[1]) && len(parts[1]) > len(prefix) {
			prefix, results, expiry = parts[1], entry.results, entry.expires
		}
	}
	c.mu.Unlock()
	var matches []aniResult
	for _, result := range results {
		for _, name := range aniNames(result, kind) {
			if strings.Contains(aniNormalize(name), normalized) {
				matches = append(matches, result)
				break
			}
		}
	}
	if results == nil || (len(matches) == 0 && prefix != normalized) {
		var err error
		matches, _, err = c.search(ctx, query, kind)
		if err != nil {
			return nil, err
		}
		entry, _ := c.cached(kind + ":" + normalized)
		expiry = entry.expires
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.put(kind+":"+normalized, matches, expiry)
	seen := make(map[string]bool)
	var choices []aniChoice
	for _, result := range matches {
		names := aniNames(result, kind)
		if len(names) == 0 {
			continue
		}
		name := names[0]
		for _, candidate := range names {
			if strings.Contains(aniNormalize(candidate), normalized) {
				name = candidate
				break
			}
		}
		name = cutRunes(name, 100)
		folded := aniNormalize(name)
		if name == "" || seen[folded] {
			continue
		}
		seen[folded] = true
		choices = append(choices, aniChoice{name: name, result: result})
		c.put(kind+":"+folded, []aniResult{result}, expiry)
		if len(choices) == 5 {
			break
		}
	}
	return choices, nil
}
