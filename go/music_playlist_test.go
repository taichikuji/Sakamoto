//go:build voicesmoke

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
)

func playlistExtractor(t *testing.T, m *musicPlayback, entries []*musicMetadata, unavailable string) {
	t.Helper()
	var playlist strings.Builder
	for _, entry := range entries {
		if err := json.NewEncoder(&playlist).Encode(entry); err != nil {
			t.Fatal(err)
		}
	}
	playlist.WriteString(`{"_type":"playlist"}`)
	base := m.sources.binary
	body := fmt.Sprintf("case \"$*\" in\n*https://page.test/playlist*) printf '%%s' '%s' ;;\n", playlist.String())
	if unavailable != "" {
		body += fmt.Sprintf("*%s*) printf '%%s' '{}' ;;\n", unavailable)
	}
	body += fmt.Sprintf("*) exec '%s' \"$@\" ;;\nesac\n", base)
	binary, _ := extractorFixture(t, body)
	m.sources.binary = binary
}

func TestMusicPlaylistRepliesMatchPinnedPythonThroughPlay(t *testing.T) {
	data, err := os.ReadFile("testdata/music-playlist.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Cases []struct {
			Name        string
			Items       int
			Reply       string
			QueuedCount int `json:"queued_count"`
		}
	}
	if err = json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures.Cases {
		if fixture.Name != "start" && fixture.Name != "queued" && fixture.Name != "unplayable" {
			continue
		}
		t.Run(fixture.Name, func(t *testing.T) {
			m, client, api, _ := musicControlFixture(t)
			var entries []*musicMetadata
			for i := range fixture.Items {
				title := fmt.Sprintf("**Song** %d", i)
				entries = append(entries, &musicMetadata{WebpageURL: fmt.Sprintf("https://page.test/song%d", i), Title: &title, Duration: json.RawMessage(`60`)})
			}
			if fixture.Name == "unplayable" {
				title := "Unavailable"
				entries = []*musicMetadata{{Title: &title}}
			}
			playlistExtractor(t, m, entries, "")
			ack := func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				if kind != discord.InteractionResponseTypeDeferredCreateMessage || data != nil {
					t.Error("playlist defer visibility differs")
				}
				return nil
			}
			if fixture.Name == "queued" {
				first := musicCommandEvent(t, client, "play", "first", ack)
				handleMusic(t.Context(), first, 42, first.SlashCommandInteractionData(), m)
				expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
			}
			e := musicCommandEvent(t, client, "play", "playlist", ack)
			handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
			expectMusicReply(t, api, fixture.Reply)
			if fixture.Name != "unplayable" {
				run := m.currentRun()
				if run == nil {
					t.Fatal("playlist lost its session")
				}
				_, queued, _ := run.snapshot()
				if len(queued) != fixture.QueuedCount {
					t.Fatalf("queued=%d want %d", len(queued), fixture.QueuedCount)
				}
			}
		})
	}
}

func TestMusicPlaylistCapacityMatchesPinnedPython(t *testing.T) {
	data, err := os.ReadFile("testdata/music-playlist.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Cases []struct {
			Name           string
			Current        bool
			Waiting, Items int
			QueuedCount    int `json:"queued_count"`
			Reply          string
		}
	}
	if err = json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures.Cases {
		if fixture.Name != "partial" && fixture.Name != "full" {
			continue
		}
		r := &musicRun{ctx: t.Context(), current: &musicTrack{Title: "Current"}, wake: make(chan struct{}, 1)}
		for range fixture.Waiting {
			r.queue = append(r.queue, &musicTrack{})
		}
		var tracks []*musicTrack
		for range fixture.Items {
			tracks = append(tracks, &musicTrack{})
		}
		start, count, problem := r.enqueuePlaylist(tracks, nil)
		got := problem
		if problem == "" {
			got = fmt.Sprintf(":ballot_box_with_check: Added **%d** tracks from the playlist to the queue.", count)
		}
		if start != nil || got != fixture.Reply || len(r.queue) != fixture.QueuedCount {
			t.Fatalf("%s: reply=%q queued=%d", fixture.Name, got, len(r.queue))
		}
	}
}

func TestMusicPlaylistSkipsUnavailableFirstTrackWithoutFalseFailure(t *testing.T) {
	m, client, api, _ := musicControlFixture(t)
	bad, good := "Unavailable", "Good"
	playlistExtractor(t, m, []*musicMetadata{{WebpageURL: "https://page.test/unavailable", Title: &bad}, {WebpageURL: "https://page.test/good", Title: &good}}, "https://page.test/unavailable")
	e := musicCommandEvent(t, client, "play", "playlist", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	})
	handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":notes: Started playlist. Now playing: **Good**\n:ballot_box_with_check: Added 0 tracks to the queue.")
	if run := m.currentRun(); run == nil {
		t.Fatal("playable replacement was disconnected")
	} else {
		current, queued, _ := run.snapshot()
		if current == nil || current.Title != "Good" || len(queued) != 0 {
			t.Fatal("playlist kept the unavailable entry")
		}
	}
}

func TestMusicAllUnavailablePlaylistUsesOriginalFailure(t *testing.T) {
	m, client, api, _ := musicControlFixture(t)
	title := "Unavailable"
	playlistExtractor(t, m, []*musicMetadata{{WebpageURL: "https://page.test/unavailable", Title: &title}}, "https://page.test/unavailable")
	e := musicCommandEvent(t, client, "play", "playlist", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	})
	handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":x: Failed to start playlist playback.")
	deadline := time.Now().Add(time.Second)
	for m.currentRun() != nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if m.currentRun() != nil {
		t.Fatal("unplayable playlist retained its connection")
	}
}

func TestMusicPlaylistDropsEntriesWithoutUsableSource(t *testing.T) {
	entries := musicPlaylistEntries(&musicMetadata{Entries: []*musicMetadata{nil, {}, {URL: "file:///etc/passwd"}, {WebpageURL: "https://page.test/a", Title: ptrMusicTest("Good")}}})
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Source, "https://") || entries[0].stream != "" {
		t.Fatal("playlist retained invalid entries or a stale stream")
	}
}
