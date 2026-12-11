package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func TestMentionSyncMatchesPythonParser(t *testing.T) {
	input, err := os.ReadFile("testdata/sync-prefix.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Input   string
		Matched bool
	}
	if err = json.Unmarshal(input, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tt := range cases {
		if got := mentionSync(tt.Input, 3); got != tt.Matched {
			t.Errorf("%q matched=%t want %t", tt.Input, got, tt.Matched)
		}
	}
}
func TestMentionSyncPublicOwnerResponseAndGuildOnlyAPI(t *testing.T) {
	for _, user := range []int{7, 8} {
		t.Run(fmt.Sprint(user), func(t *testing.T) {
			var message discord.MessageCreate
			var syncs int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/applications/@me"):
					fmt.Fprint(w, `{"id":"3","owner":{"id":"7"}}`)
				case r.Method == http.MethodPut:
					syncs++
					if r.URL.Path != "/applications/3/guilds/42/commands" {
						t.Error("sync escaped test guild")
					}
					fmt.Fprint(w, `[]`)
				case r.Method == http.MethodPost:
					if r.URL.Path != "/channels/11/messages" {
						t.Error("unexpected response channel")
					}
					_ = json.NewDecoder(r.Body).Decode(&message)
					fmt.Fprint(w, `{"id":"55","channel_id":"11","type":0,"author":{"id":"3"}}`)
				default:
					t.Error("unexpected REST call", r.URL.Path)
				}
			}))
			defer server.Close()
			api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
			e := &events.MessageCreate{GenericMessage: &events.GenericMessage{GenericEvent: events.NewGenericEvent(&bot.Client{Rest: api, ApplicationID: 3}, 0, 0)}}
			e.ChannelID = 11
			e.Message.Author.ID = snowflake.ID(user)
			if err := replyPrefixSync(t.Context(), e, 42, operationCommands(), &applicationOwners{}); err != nil {
				t.Fatal(err)
			}
			if message.Flags != 0 {
				t.Fatal("mention reply private")
			}
			if user == 8 && (message.Content != ":x: Only the bot owner can run this command." || syncs != 0) {
				t.Fatal("non-owner sync allowed")
			}
			if user == 7 && (syncs != 1 || message.Content != "No commands synced guild 42.\n\n**Note:** Restart Discord client to see changes.") {
				t.Fatal("owner response differs", message.Content)
			}
		})
	}
}
