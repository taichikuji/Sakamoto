//go:build voicesmoke

package main

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestMusicQueuePayloadsMatchPinnedPython(t *testing.T) {
	data, err := os.ReadFile("testdata/music-queue.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Commands []any
		Cases    []struct {
			Name            string
			Current         *musicTrack
			Queued          []*musicTrack
			Paused, Skipped bool
			Embed           discord.Embed
		}
		Buttons []struct {
			Label    string
			Style    discord.ButtonStyle
			Disabled bool
		}
		Markdown []struct{ Input, Output string }
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for i, want := range fixture.Commands {
		encoded, _ := json.Marshal(musicQueueCommands()[i])
		var got any
		_ = json.Unmarshal(encoded, &got)
		if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(want)) {
			t.Errorf("registration differs: %s", encoded)
		}
	}
	for _, tt := range fixture.Cases {
		var skipped *musicTrack
		if tt.Skipped {
			skipped = tt.Current
		}
		if got := musicQueueEmbed(tt.Current, tt.Queued, tt.Paused, skipped); !reflect.DeepEqual(got, tt.Embed) {
			t.Errorf("%s: embed differs: got %#v want %#v", tt.Name, got, tt.Embed)
		}
	}
	for _, tt := range fixture.Markdown {
		if got := escapeNeededMarkdown(tt.Input); got != tt.Output {
			t.Errorf("Markdown %q: got %q want %q", tt.Input, got, tt.Output)
		}
	}
	for _, disabled := range []bool{false, true} {
		encoded, _ := json.Marshal(musicQueueButtons("fixture", disabled))
		var rows []struct {
			Components []struct {
				Label, CustomID string
				Style           discord.ButtonStyle
				Disabled        bool
			}
		}
		// Custom IDs are per-view implementation details, unlike label/style/order.
		if err := json.Unmarshal(encoded, &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || len(rows[0].Components) != len(fixture.Buttons) {
			t.Fatal("button count differs")
		}
		for i, button := range rows[0].Components {
			if button.Label != fixture.Buttons[i].Label || button.Style != fixture.Buttons[i].Style || button.Disabled != disabled {
				t.Fatalf("buttons differ: %s", encoded)
			}
		}
	}
}
