//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const radioGardenAPI = "https://radio.garden/api"

var errStationNotFound = errors.New("no radio station found")
var gardenSearchClient = &http.Client{
	Timeout:       8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type gardenPage struct {
	Type  string      `json:"type"`
	Title string      `json:"title"`
	URL   string      `json:"url"`
	Href  string      `json:"href"`
	Page  *gardenPage `json:"page"`
}

func searchRadioGarden(ctx context.Context, client *http.Client, api, query string) (title, stream string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/search?"+url.Values{"q": {query}}.Encode(), nil)
	if err != nil {
		return "", "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("Radio Garden search returned HTTP %d", res.StatusCode)
	}
	var result struct {
		Hits struct {
			Hits []struct {
				Source gardenPage `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&result); err != nil {
		return "", "", err
	}
	for _, hit := range result.Hits.Hits {
		page := &hit.Source
		if page.Page != nil {
			page = page.Page
		}
		if page.Type != "channel" {
			continue
		}
		for _, href := range []string{page.URL, page.Href} {
			link, err := url.Parse(href)
			if err != nil || (link.Host != "" && link.Host != "radio.garden" && link.Host != "www.radio.garden") {
				continue
			}
			parts := strings.Split(strings.Trim(link.Path, "/"), "/")
			if len(parts) != 3 || parts[0] != "listen" || !validStationID(parts[2]) {
				continue
			}
			title := strings.TrimSpace(page.Title)
			if title == "" {
				title = "Radio Garden station"
			}
			return title, api + "/ara/content/listen/" + parts[2] + "/channel.mp3", nil
		}
	}
	return "", "", errStationNotFound
}

func validStationID(id string) bool {
	return len(id) > 0 && len(id) <= 64 && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) < 0
}
