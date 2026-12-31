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

const developmentApplication snowflake.ID = 123
const developmentGuild snowflake.ID = 42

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
func TestMentionSyncPublicOwnerResponseAndDevelopmentCleanup(t *testing.T) {
	for _, user := range []int{7, 8} {
		t.Run(fmt.Sprint(user), func(t *testing.T) {
			var message discord.MessageCreate
			var syncs int
			var globalClears int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/applications/@me"):
					fmt.Fprintf(w, `{"id":"%s","owner":{"id":"7"}}`, developmentApplication)
				case r.Method == http.MethodGet && r.URL.Path == "/applications/"+developmentApplication.String()+"/commands":
					fmt.Fprintf(w, `[{"id":"55","application_id":"%s","type":1,"name":"old","description":"Legacy command"}]`, developmentApplication)
				case r.Method == http.MethodPut && r.URL.Path == "/applications/"+developmentApplication.String()+"/commands":
					var commands []json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&commands); err != nil || commands == nil || len(commands) != 0 {
						t.Error("cleanup must send an empty JSON array, never register globals")
					}
					globalClears++
					fmt.Fprint(w, `[]`)
				case r.Method == http.MethodPut:
					syncs++
					if r.URL.Path != "/applications/"+developmentApplication.String()+"/guilds/"+developmentGuild.String()+"/commands" {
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
			e := &events.MessageCreate{GenericMessage: &events.GenericMessage{GenericEvent: events.NewGenericEvent(&bot.Client{Rest: api, ApplicationID: developmentApplication}, 0, 0)}}
			e.ChannelID = 11
			e.Message.Author.ID = snowflake.ID(user)
			if err := replyPrefixSync(t.Context(), e, developmentGuild, operationCommands(), &applicationOwners{}); err != nil {
				t.Fatal(err)
			}
			if message.Flags != 0 {
				t.Fatal("mention reply private")
			}
			if user == 8 && (message.Content != ":x: Only the bot owner can run this command." || syncs != 0 || globalClears != 0) {
				t.Fatal("non-owner sync allowed")
			}
			if user == 7 && (syncs != 1 || globalClears != 0 || message.Content != "No commands synced guild "+developmentGuild.String()+".\n\n**Note:** Restart Discord client to see changes.") {
				t.Fatal("owner response differs", message.Content)
			}
		})
	}
}

func TestProductionSyncWireScope(t *testing.T) {
	production = true
	defer func() { production = false }()
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		var payload []struct {
			Name     string
			Contexts []int
		}
		if r.Method != "PUT" || json.NewDecoder(r.Body).Decode(&payload) != nil || payload == nil {
			t.Error("wrong request")
		}
		if len(paths) == 1 {
			if len(payload) != 2 || payload[1].Name != "sync" || len(payload[1].Contexts) != 1 || payload[1].Contexts[0] != 0 {
				t.Errorf("wrong catalogue: %v", payload)
			}
		} else if len(payload) != 0 {
			t.Error("duplicated guild commands")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "[]")
	}))
	defer server.Close()
	api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
	_, err := syncCommands(t.Context(), api, 123, 42, operationCommands())
	if err != nil || strings.Join(paths, ",") != "/applications/123/commands,/applications/123/guilds/42/commands" {
		t.Fatal(paths, err)
	}
}
