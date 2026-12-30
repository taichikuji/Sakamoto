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
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type simulatedClear struct {
	pages      [][]discord.Message
	fetched    int
	bulk       [][]snowflake.ID
	individual []snowflake.ID
	failID     snowflake.ID
}

func TestClearMatchesPinnedPython(t *testing.T) {
	t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", "42")
	input, err := os.ReadFile("testdata/clear.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Command any
		Replies []struct {
			Name    string
			Count   int
			User    *string
			Channel string
			Failure bool
			Text    string
			Private bool
		}
		Permissions []struct {
			Caller, Bot uint64
			Text        string
		}
	}
	if err = json.Unmarshal(input, &cases); err != nil {
		t.Fatal(err)
	}
	commandJSON, _ := json.Marshal(clearCommand())
	var command any
	_ = json.Unmarshal(commandJSON, &command)
	if !reflect.DeepEqual(normalizeCommandPayload(command), normalizeCommandPayload(cases.Command)) {
		t.Fatalf("command differs: %s", commandJSON)
	}
	for _, tt := range cases.Permissions {
		if text := clearPermissionError(discord.Permissions(tt.Caller), discord.Permissions(tt.Bot)); text != tt.Text {
			t.Errorf("permissions %d/%d: %q want %q", tt.Caller, tt.Bot, text, tt.Text)
		}
	}
	for _, tt := range cases.Replies {
		t.Run(tt.Name, func(t *testing.T) {
			result := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					messages := make([]discord.Message, tt.Count)
					for i := range messages {
						messages[i] = discord.Message{ID: snowflake.New(time.Now().Add(-time.Duration(i+1) * time.Second)), Author: discord.User{ID: 7}}
					}
					_ = json.NewEncoder(w).Encode(messages)
				case http.MethodPatch:
					var update discord.MessageUpdate
					if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
						t.Error(err)
					}
					result <- *update.Content
					fmt.Fprint(w, `{"id":"55","channel_id":"11","type":0,"author":{"id":"3"}}`)
				default:
					if tt.Failure {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"code":50013,"message":"simulated delete failure"}`)
					} else {
						w.WriteHeader(http.StatusNoContent)
					}
				}
			}))
			defer server.Close()
			api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
			e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(&bot.Client{Rest: api}, 0, 0)}
			options := []any{}
			if tt.Name != "default" {
				options = append(options, map[string]any{"type": 4, "name": "amount", "value": max(tt.Count, 1)})
			}
			if tt.User != nil {
				options = append(options, map[string]any{"type": 6, "name": "user", "value": "7"})
			}
			optionsJSON, _ := json.Marshal(options)
			nick, global := any(nil), any(nil)
			username := "Username"
			if tt.Name == "filtered nickname" {
				nick = *tt.User
			}
			if tt.Name == "filtered global name" {
				global = *tt.User
			}
			resolved, _ := json.Marshal(map[string]any{"members": map[string]any{"7": map[string]any{"nick": nick}}, "users": map[string]any{"7": map[string]any{"id": "7", "username": username, "global_name": global}}})
			kind := 0
			if tt.Channel == "voice" {
				kind = 2
			}
			payload := fmt.Sprintf(`{"application_id":"3","token":"fixture","guild_id":"42","channel":{"id":"11","type":%d},"app_permissions":"74752","member":{"user":{"id":"8"},"permissions":"8192"},"data":{"type":1,"name":"clear","options":%s,"resolved":%s}}`, kind, optionsJSON, resolved)
			if err = json.Unmarshal([]byte(payload), &e.ApplicationCommandInteraction); err != nil {
				t.Fatal(err)
			}
			e.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				message := data.(discord.MessageCreate)
				if (message.Flags == discord.MessageFlagEphemeral) != tt.Private {
					t.Error("visibility differs")
				}
				if kind == discord.InteractionResponseTypeCreateMessage {
					result <- message.Content
				} else if kind != discord.InteractionResponseTypeDeferredCreateMessage {
					t.Error("unexpected acknowledgement")
				}
				return nil
			}
			handleClear(t.Context(), e, e.Data.(discord.SlashCommandInteractionData))
			select {
			case got := <-result:
				if got != tt.Text {
					t.Errorf("%q want %q", got, tt.Text)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("no final response")
			}
		})
	}
}

func TestUnfilteredClearSkipsSystemMessagesWithinRequestedHistory(t *testing.T) {
	now := time.Now()
	api := &simulatedClear{pages: [][]discord.Message{{{ID: snowflake.New(now.Add(-time.Hour)), Type: discord.MessageTypeThreadStarterMessage}, {ID: snowflake.New(now.Add(-2 * time.Hour))}}}}
	count, err := clearMessages(t.Context(), api, 42, 2, 0, now)
	if err != nil || count != 1 || api.fetched != 1 || len(api.bulk) != 0 || len(api.individual) != 1 {
		t.Fatalf("count=%d error=%v api=%+v", count, err, api)
	}
}

func (s *simulatedClear) GetMessages(_ snowflake.ID, _ snowflake.ID, _ snowflake.ID, _ snowflake.ID, _ int, _ ...rest.RequestOpt) ([]discord.Message, error) {
	s.fetched++
	if s.fetched > len(s.pages) {
		return nil, nil
	}
	return s.pages[s.fetched-1], nil
}
func (s *simulatedClear) DeleteMessage(_ snowflake.ID, id snowflake.ID, _ ...rest.RequestOpt) error {
	if id == s.failID {
		return errors.New("simulated delete failure")
	}
	s.individual = append(s.individual, id)
	return nil
}
func (s *simulatedClear) BulkDeleteMessages(_ snowflake.ID, ids []snowflake.ID, _ ...rest.RequestOpt) error {
	s.bulk = append(s.bulk, ids)
	return nil
}

func TestClearPermissions(t *testing.T) {
	all := discord.PermissionViewChannel | discord.PermissionReadMessageHistory | discord.PermissionManageMessages
	if got := clearPermissionError(0, all); got != "You need Manage Messages to use this command." {
		t.Fatalf("caller: %s", got)
	}
	if got := clearPermissionError(all, all&^discord.PermissionManageMessages); got != "Sakamoto needs these permissions here: Manage Messages." {
		t.Fatalf("bot: %s", got)
	}
	if got := clearPermissionError(discord.PermissionAdministrator, discord.PermissionAdministrator); got != "" {
		t.Fatal(got)
	}
}

func TestClearRecentBulkOldIndividualAndPartialFailure(t *testing.T) {
	now := time.Now()
	recent1 := snowflake.New(now.Add(-time.Hour))
	recent2 := snowflake.New(now.Add(-2 * time.Hour))
	old1 := snowflake.New(now.Add(-15 * 24 * time.Hour))
	old2 := snowflake.New(now.Add(-16 * 24 * time.Hour))
	api := &simulatedClear{pages: [][]discord.Message{{{ID: recent1}, {ID: recent2}, {ID: old1}, {ID: old2}}}, failID: old2}
	deleted, err := clearMessages(context.Background(), api, 42, 4, 0, now)
	if err == nil || deleted != 3 || len(api.bulk) != 1 || len(api.bulk[0]) != 2 || len(api.individual) != 1 || api.individual[0] != old1 {
		t.Fatalf("partial deletion=%d err=%v api=%+v", deleted, err, api)
	}
}

func TestFilteredClearPaginatesAndSkipsSystemMessages(t *testing.T) {
	now := time.Now()
	var first []discord.Message
	for i := 0; i < 100; i++ {
		first = append(first, discord.Message{ID: snowflake.New(now.Add(-time.Duration(i+1) * time.Second)), Author: discord.User{ID: 8}})
	}
	first[0].Author.ID = 7
	first[0].Type = discord.MessageTypeThreadStarterMessage
	match := discord.Message{ID: snowflake.New(now.Add(-time.Hour)), Author: discord.User{ID: 7}}
	api := &simulatedClear{pages: [][]discord.Message{first, {match}}}
	deleted, err := clearMessages(context.Background(), api, 42, 1, 7, now)
	if err != nil || deleted != 1 || api.fetched != 2 || len(api.bulk) != 0 || len(api.individual) != 1 || api.individual[0] != match.ID {
		t.Fatalf("filtered count=%d err=%v api=%+v", deleted, err, api)
	}
}

func TestClearRejectsRangeAndCancellationBeforeSideEffects(t *testing.T) {
	for _, amount := range []int{0, 101} {
		api := &simulatedClear{}
		if _, err := clearMessages(context.Background(), api, 42, amount, 0, time.Now()); err == nil || api.fetched != 0 {
			t.Fatal("range caused side effects")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	api := &simulatedClear{}
	if _, err := clearMessages(ctx, api, 42, 1, 0, time.Now()); !errors.Is(err, context.Canceled) || api.fetched != 0 {
		t.Fatal("cancelled operation ran")
	}
}

func TestClearRequiresExplicitModerationGuild(t *testing.T) {
	e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(&bot.Client{}, 0, 0)}
	payload := `{"guild_id":"42","channel":{"id":"11","type":0},"app_permissions":"74752","member":{"user":{"id":"8"},"permissions":"8192"},"data":{"type":1,"name":"clear"}}`
	if err := json.Unmarshal([]byte(payload), &e.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	for _, guild := range []string{"", "43"} {
		t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", guild)
		replied := false
		e.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			message := data.(discord.MessageCreate)
			replied = kind == discord.InteractionResponseTypeCreateMessage && message.Flags == discord.MessageFlagEphemeral && message.Content == "Message deletion is disabled in this development server."
			return nil
		}
		handleClear(t.Context(), e, e.Data.(discord.SlashCommandInteractionData))
		if !replied {
			t.Fatal("expected private refusal before attempting deletion")
		}
	}
}
