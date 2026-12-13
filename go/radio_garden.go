//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
)

const radioGardenAPI = "https://radio.garden/api"

var errStationNotFound = errors.New("no radio station found")
var gardenSearchClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type gardenPage struct {
	Type     string      `json:"type"`
	Title    string      `json:"title"`
	Subtitle string      `json:"subtitle"`
	URL      string      `json:"url"`
	Href     string      `json:"href"`
	Page     *gardenPage `json:"page"`
}
type gardenStation struct{ ID, Title string }
type gardenClient struct {
	http *http.Client
	api  string
}
type gardenPayload struct {
	Hits struct {
		Hits []struct {
			Source gardenPage `json:"_source"`
		} `json:"hits"`
	} `json:"hits"`
	Data json.RawMessage `json:"data"`
}
type gardenProviderError struct {
	status int
	cause  error
}

func (e *gardenProviderError) Error() string {
	if e.status != 0 {
		return fmt.Sprintf("Radio Garden returned HTTP %d", e.status)
	}
	return "Radio Garden request failed"
}
func (e *gardenProviderError) Unwrap() error { return e.cause }

type gardenInputError string

func (e gardenInputError) Error() string { return string(e) }

func (g *gardenClient) fetch(ctx context.Context, path string, params url.Values) (*gardenPayload, error) {
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(g.api, "/") + path
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(work, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, &gardenProviderError{cause: err}
	}
	req.Header.Set("User-Agent", "Sakamoto (+https://github.com/taichikuji/Sakamoto)")
	res, err := g.http.Do(req)
	if err != nil {
		return nil, &gardenProviderError{cause: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, &gardenProviderError{status: res.StatusCode}
	}
	var result gardenPayload
	if err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&result); err != nil {
		return nil, &gardenProviderError{cause: err}
	}
	return &result, nil
}
func channelIDFromRadioHref(href string) string {
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	var parts []string
	for _, part := range strings.Split(u.EscapedPath(), "/") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) >= 3 && parts[len(parts)-3] == "listen" {
		return parts[len(parts)-1]
	}
	return ""
}
func radioInputID(value string) string {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Scheme != "" && u.Host != "" {
		host := strings.ToLower(u.Host)
		if u.User != nil || (host != "radio.garden" && host != "www.radio.garden") {
			return ""
		}
		return channelIDFromRadioHref(u.EscapedPath())
	}
	return raw
}
func radioStationPage(page *gardenPage) *gardenPage {
	if page.Page != nil {
		page = page.Page
	}
	if page.Type != "channel" {
		return nil
	}
	return page
}
func radioStationTitle(title string) string {
	if title == "" {
		return "Unknown Station"
	}
	return title
}
func (g *gardenClient) streamURL(id string) string {
	return strings.TrimRight(g.api, "/") + "/ara/content/listen/" + id + "/channel.mp3"
}
func (g *gardenClient) search(ctx context.Context, query string) (*gardenPage, error) {
	payload, err := g.fetch(ctx, "/search", url.Values{"q": {strings.TrimSpace(query)}})
	if err != nil {
		return nil, err
	}
	for _, hit := range payload.Hits.Hits {
		page := radioStationPage(&hit.Source)
		if page != nil && validStationID(channelIDFromRadioHref(page.URL)) {
			return page, nil
		}
	}
	return nil, errStationNotFound
}
func (g *gardenClient) resolve(ctx context.Context, query *string) (gardenStation, error) {
	if query == nil {
		return g.randomStation(ctx)
	}
	raw := strings.TrimSpace(*query)
	if raw == "" {
		return gardenStation{}, gardenInputError("You must provide a station query, URL, or channel ID.")
	}
	if id := radioInputID(raw); validStationID(id) {
		payload, err := g.fetch(ctx, "/ara/content/channel/"+url.PathEscape(id), nil)
		var provider *gardenProviderError
		if err != nil && !(errors.As(err, &provider) && (provider.status == 400 || provider.status == 404)) {
			return gardenStation{}, err
		}
		if err == nil && len(payload.Data) > 0 && string(payload.Data) != "null" && string(payload.Data) != "{}" {
			var channel struct {
				Title string `json:"title"`
			}
			if err = json.Unmarshal(payload.Data, &channel); err != nil {
				return gardenStation{}, &gardenProviderError{cause: err}
			}
			return gardenStation{ID: id, Title: radioStationTitle(channel.Title)}, nil
		}
	}
	page, err := g.search(ctx, raw)
	if errors.Is(err, errStationNotFound) {
		return gardenStation{}, gardenInputError("No radio station found for that query.")
	}
	if err != nil {
		return gardenStation{}, err
	}
	id := channelIDFromRadioHref(page.URL)
	if !validStationID(id) {
		return gardenStation{}, gardenInputError("Could not resolve a station stream ID from search results.")
	}
	return gardenStation{ID: id, Title: radioStationTitle(page.Title)}, nil
}
func (g *gardenClient) suggestions(ctx context.Context, current string) ([]discord.AutocompleteChoice, error) {
	choices := []discord.AutocompleteChoice{}
	query := strings.TrimSpace(current)
	if utf8.RuneCountInString(query) < 2 {
		return choices, nil
	}
	payload, err := g.fetch(ctx, "/search", url.Values{"q": {query}})
	if err != nil {
		return choices, err
	}
	seen := make(map[string]bool)
	for _, hit := range payload.Hits.Hits {
		page := radioStationPage(&hit.Source)
		if page == nil {
			continue
		}
		href := page.URL
		if href == "" {
			href = page.Href
		}
		id := channelIDFromRadioHref(href)
		if !validStationID(id) || seen[id] {
			continue
		}
		seen[id] = true
		title := strings.TrimSpace(radioStationTitle(page.Title))
		subtitle := strings.TrimSpace(page.Subtitle)
		if subtitle != "" {
			title += " (" + subtitle + ")"
		}
		name := cutRunes(title, 100)
		if name == "" {
			name = "Unknown Station"
		}
		choices = append(choices, discord.AutocompleteChoiceString{Name: name, Value: cutRunes(id, 100)})
		if len(choices) == 5 {
			break
		}
	}
	return choices, nil
}
func (g *gardenClient) placeChannels(ctx context.Context, id string) ([]gardenPage, error) {
	payload, err := g.fetch(ctx, "/ara/content/page/"+url.PathEscape(id)+"/channels", nil)
	if err != nil {
		return nil, err
	}
	var data struct {
		Content []struct {
			Items []gardenPage `json:"items"`
		} `json:"content"`
	}
	if len(payload.Data) > 0 && string(payload.Data) != "null" {
		if err = json.Unmarshal(payload.Data, &data); err != nil {
			return nil, &gardenProviderError{cause: err}
		}
	}
	var channels []gardenPage
	if len(data.Content) > 0 {
		for _, item := range data.Content[0].Items {
			if page := radioStationPage(&item); page != nil {
				channels = append(channels, *page)
			}
		}
	}
	return channels, nil
}
func (g *gardenClient) randomStation(ctx context.Context) (gardenStation, error) {
	payload, err := g.fetch(ctx, "/ara/content/places", nil)
	if err != nil {
		return gardenStation{}, err
	}
	var data struct {
		List []struct {
			ID string `json:"id"`
		} `json:"list"`
	}
	if len(payload.Data) > 0 && string(payload.Data) != "null" {
		if err = json.Unmarshal(payload.Data, &data); err != nil {
			return gardenStation{}, &gardenProviderError{cause: err}
		}
	}
	if len(data.List) == 0 {
		return gardenStation{}, gardenInputError("No radio places available.")
	}
	selected := make(map[int]bool)
	var lastError error
	for len(selected) < min(5, len(data.List)) {
		index := rand.IntN(len(data.List))
		if selected[index] {
			continue
		}
		selected[index] = true
		id := data.List[index].ID
		if id == "" {
			continue
		}
		channels, err := g.placeChannels(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				return gardenStation{}, err
			}
			lastError = err
			continue
		}
		if len(channels) == 0 {
			continue
		}
		station := channels[rand.IntN(len(channels))]
		href := station.Href
		if href == "" {
			href = station.URL
		}
		if id := channelIDFromRadioHref(href); validStationID(id) {
			return gardenStation{ID: id, Title: radioStationTitle(station.Title)}, nil
		}
	}
	if lastError != nil {
		return gardenStation{}, lastError
	}
	return gardenStation{}, gardenInputError("Could not find a random radio station. Try again.")
}
func (g *gardenClient) resolveStream(ctx context.Context, id string) (string, error) {
	if !validStationID(id) {
		return "", gardenInputError("Could not resolve a playable radio stream.")
	}
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	endpoint := g.streamURL(id)
	req, err := http.NewRequestWithContext(work, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", gardenInputError("Could not resolve a playable radio stream.")
	}
	req.Header.Set("User-Agent", "Sakamoto (+https://github.com/taichikuji/Sakamoto)")
	client := *g.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return "", gardenInputError("Could not resolve a playable radio stream.")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 301, 302, 303, 307, 308:
		if location := res.Header.Get("Location"); location != "" {
			base, _ := url.Parse(endpoint)
			resolved, err := base.Parse(location)
			if err == nil {
				if _, err := directAudioURL(resolved.String()); err == nil {
					return resolved.String(), nil
				}
			}
		}
	case 200:
		return endpoint, nil
	}
	return "", gardenInputError("Could not resolve a playable radio stream.")
}

// Keep the inherited search/stream regression using the shared provider path.
func searchRadioGarden(ctx context.Context, client *http.Client, api, query string) (string, string, error) {
	garden := &gardenClient{http: client, api: api}
	page, err := garden.search(ctx, query)
	if err != nil {
		return "", "", err
	}
	return radioStationTitle(page.Title), garden.streamURL(channelIDFromRadioHref(page.URL)), nil
}
func validStationID(id string) bool {
	return len(id) > 0 && len(id) <= 64 && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) < 0
}
