package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

func TestHelpOutputsMatchPinnedPython(t *testing.T) {
	input, err := os.ReadFile("testdata/help.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    *string
		Private bool
		Text    string
		Embed   *discord.Embed
	}
	if err = json.Unmarshal(input, &cases); err != nil {
		t.Fatal(err)
	}
	catalog, err := helpCatalog([]discord.SlashCommandCreate{helpCommand(), clearCommand(), analyticsCommand(), anilistCommand()})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range cases {
		var got *discord.Embed
		private := tt.Name != nil
		text := ""
		if tt.Name == nil {
			page := helpOverview(catalog)[0]
			got = &page
		} else {
			for _, entry := range walkHelp(catalog, "") {
				if entry.Name == normalizeCommand(*tt.Name) {
					embed := helpDetail(entry)
					got = &embed
					break
				}
			}
			if got == nil {
				text = fmt.Sprintf("Command `%s` not found.", *tt.Name)
			}
		}
		if !reflect.DeepEqual(got, tt.Embed) || private != tt.Private || text != tt.Text {
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(tt.Embed)
			t.Errorf("name=%v got %s %q private=%t; want %s %q private=%t", tt.Name, gotJSON, text, private, wantJSON, tt.Text, tt.Private)
		}
	}
}

func TestHelpPreservesUsageAndSubcommands(t *testing.T) {
	commands := []discord.SlashCommandCreate{
		{Name: "queue", Description: "Show the queue."},
		{Name: "play", Description: "Play a track.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{Name: "query", Description: "URL.", Required: true}}},
		{Name: "radio", Description: "Radio.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionSubCommand{Name: "search", Description: "Search.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{Name: "query", Description: "Station.", Required: true}}}}},
	}
	entries, err := helpCatalog(commands)
	if err != nil {
		t.Fatal(err)
	}
	page := helpOverview(entries)[0]
	if page.Fields[0].Value != "Show the queue." || !strings.Contains(page.Fields[1].Value, "`/play <query>`") || !strings.Contains(page.Fields[2].Value, "/radio search <query>") {
		t.Fatalf("overview: %#v", page)
	}
	flat := walkHelp(entries, "")
	if detail := helpDetail(flat[3]); detail.Fields[0].Value != "`/radio search <query>`" || !strings.Contains(detail.Fields[1].Value, "required") {
		t.Fatalf("detail: %#v", detail)
	}
	if normalizeCommand(" /RADIO   search  ") != "radio search" {
		t.Fatal("name normalization")
	}
}

func helpClick(user int, respond events.InteractionResponderFunc) *events.ComponentInteractionCreate {
	e := &events.ComponentInteractionCreate{Respond: respond}
	input := fmt.Sprintf(`{"guild_id":"42","member":{"user":{"id":"%d"}},"data":{"component_type":2,"custom_id":"help:1:next"},"message":{"id":"1","channel_id":"2"}}`, user)
	if err := json.Unmarshal([]byte(input), &e.ComponentInteraction); err != nil {
		panic(err)
	}
	return e
}

func TestHelpPaginationOwnerConcurrencyAndExpiry(t *testing.T) {
	var entries []helpEntry
	for i := 0; i < 16; i++ {
		entries = append(entries, helpEntry{Name: fmt.Sprintf("command%d", i), Description: "Example."})
	}
	pages := helpOverview(entries)
	if len(pages) != 4 || len(pages[0].Fields) != 5 || pages[3].Footer.Text != "Page 4 of 4" {
		t.Fatalf("pages: %#v", pages)
	}
	view := &pageView{owner: 7, pages: pages}
	private := func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if data.(discord.MessageCreate).Flags != discord.MessageFlagEphemeral {
			t.Error("ownership/expiry response not private")
		}
		return nil
	}
	if err := view.turn(helpClick(8, private), "help:1", 1); err != nil || view.index != 0 {
		t.Fatal("another user advanced pages")
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := view.turn(helpClick(7, func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				if kind != discord.InteractionResponseTypeUpdateMessage || data.(discord.MessageUpdate).Embeds == nil {
					t.Error("not a message edit")
				}
				return nil
			}), "help:1", 1)
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if view.index != 3 {
		t.Fatalf("index=%d", view.index)
	}
	view.expired = true
	_ = view.turn(helpClick(7, private), "help:1", -1)
	if view.index != 3 {
		t.Fatal("expired pages changed")
	}
	row := view.components("help:1")[0].(discord.ActionRowComponent)
	for _, component := range row.Components {
		if !component.(discord.ButtonComponent).Disabled {
			t.Fatal("expiry left a live button")
		}
	}
}
