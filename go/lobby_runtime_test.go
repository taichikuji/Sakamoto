package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func lobbyRuntimeFixture(t *testing.T, handler http.HandlerFunc) (*lobbyRuntime, *bot.Client) {
	t.Helper()
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := newLobbyStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
	client := &bot.Client{Rest: api, ApplicationID: 3, Caches: cache.New(cache.WithCaches(cache.FlagGuilds, cache.FlagVoiceStates))}
	ctx, cancel := context.WithCancel(t.Context())
	r := newLobbyRuntime(ctx, func() snowflake.ID { return 42 }, store)
	t.Cleanup(func() { cancel(); r.close() })
	return r, client
}
func TestLobbyRuntimeCoalescesJoinsAndDeletesOnlyEmptyRoom(t *testing.T) {
	var created, moved, deleted, controls int
	r, client := lobbyRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet:
			fmt.Fprintf(w, `{"id":%q,"guild_id":"42","type":2,"name":"Generator","parent_id":"25"}`, strings.TrimPrefix(req.URL.Path, "/channels/"))
		case req.URL.Path == "/guilds/42/channels":
			created++
			var input map[string]any
			_ = json.NewDecoder(req.Body).Decode(&input)
			if input["name"] != "⏲️ Owner's lobby" {
				t.Error("room name differs")
			}
			fmt.Fprint(w, `{"id":"20","guild_id":"42","type":2,"name":"room"}`)
		case req.Method == http.MethodPatch:
			moved++
			fmt.Fprint(w, `{"user":{"id":"7","username":"Owner"}}`)
		case req.Method == http.MethodDelete:
			deleted++
			w.WriteHeader(204)
		case req.URL.Path == "/channels/20/messages":
			controls++
			var input struct {
				Embeds     []discord.Embed
				Components []json.RawMessage
			}
			_ = json.NewDecoder(req.Body).Decode(&input)
			if len(input.Embeds) != 1 || len(input.Components) != 1 {
				t.Error("missing controls")
			}
			fmt.Fprint(w, `{"id":"50","channel_id":"20","type":0,"author":{"id":"3"}}`)
		default:
			t.Error("unexpected request", req.Method, req.URL.Path)
		}
	})
	_, _, _ = r.store.set(t.Context(), 42, 11, "Generator")
	generator := snowflake.ID(11)
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 7, ChannelID: &generator})
	member := discord.Member{GuildID: 42, User: discord.User{ID: 7, Username: "Owner"}}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if err := r.voiceUpdate(t.Context(), client, 42, member, 0, 11); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if created != 1 || moved != 1 || controls != 1 || deleted != 0 || !r.store.tracked(20) {
		t.Fatalf("create=%d move=%d controls=%d delete=%d", created, moved, controls, deleted)
	}
	room := snowflake.ID(20)
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 7, ChannelID: &room})
	if err := r.voiceUpdate(t.Context(), client, 42, member, 11, 20); err != nil {
		t.Fatal(err)
	}
	// An old empty-room callback cannot remove a room now occupied by someone else.
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 7})
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 8, ChannelID: &room})
	if err := r.voiceUpdate(t.Context(), client, 42, member, 20, 0); err != nil {
		t.Fatal(err)
	}
	if deleted != 0 || !r.store.tracked(20) {
		t.Fatal("stale callback deleted occupied room")
	}
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 8})
	if err := r.voiceUpdate(t.Context(), client, 42, discord.Member{User: discord.User{ID: 8}}, 20, 0); err != nil {
		t.Fatal(err)
	}
	if deleted != 1 || r.store.tracked(20) || r.store.control(20) != nil {
		t.Fatal("empty room not released")
	}
}
func TestLobbyRuntimeReconcileWaitsForCacheAndKeepsOtherGuilds(t *testing.T) {
	deleted := map[string]bool{}
	r, client := lobbyRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		id := strings.TrimPrefix(req.URL.Path, "/channels/")
		if req.Method == http.MethodDelete {
			deleted[id] = true
			w.WriteHeader(204)
			return
		}
		if id == "21" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"code":10003,"message":"missing"}`)
			return
		}
		guild := "42"
		if id == "22" {
			guild = "99"
		}
		fmt.Fprintf(w, `{"id":%q,"guild_id":%q,"type":2,"name":"room"}`, id, guild)
	})
	for _, id := range []snowflake.ID{20, 21, 22, 23} {
		if err := r.store.trackOwned(t.Context(), id, 42, 7); err != nil {
			t.Fatal(err)
		}
	}
	r.reconcile(client)
	r.workers.Wait()
	if len(deleted) != 0 {
		t.Fatal("cleaned before ready")
	}
	occupied := snowflake.ID(23)
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 7, ChannelID: &occupied})
	r.ready.Add(1)
	r.reconcile(client)
	r.workers.Wait()
	if !deleted["20"] || len(deleted) != 1 || r.store.tracked(21) || !r.store.tracked(22) || !r.store.tracked(23) {
		t.Fatal("reconciliation deleted wrong rooms or retained ghost", deleted)
	}
	r.reconcile(client)
	r.workers.Wait()
	if len(deleted) != 1 {
		t.Fatal("repeated generation cleanup")
	}
}
func lobbyComponentEvent(t *testing.T, client *bot.Client, user int, action string, respond events.InteractionResponderFunc) *events.ComponentInteractionCreate {
	t.Helper()
	e := &events.ComponentInteractionCreate{GenericEvent: events.NewGenericEvent(client, 0, 0), Respond: respond}
	input := fmt.Sprintf(`{"id":"51","application_id":"3","token":"fixture","guild_id":"42","member":{"user":{"id":"%d"}},"data":{"component_type":2,"custom_id":"lobby:20:%s"},"message":{"id":"50","channel_id":"20"}}`, user, action)
	if err := json.Unmarshal([]byte(input), &e.ComponentInteraction); err != nil {
		t.Fatal(err)
	}
	return e
}
func TestLobbyRuntimeOwnerOnlyButtonsAndPrivateLockReply(t *testing.T) {
	var followup discord.MessageCreate
	var update discord.MessageUpdate
	r, client := lobbyRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.URL.Path == "/guilds/42/roles":
			fmt.Fprint(w, `[{"id":"42"}]`)
		case req.URL.Path == "/channels/20":
			fmt.Fprint(w, `{"id":"20","guild_id":"42","type":2,"name":"room"}`)
		case req.Method == http.MethodPatch:
			_ = json.NewDecoder(req.Body).Decode(&update)
			fmt.Fprint(w, `{"id":"50","channel_id":"20","type":0,"author":{"id":"3"}}`)
		case req.Method == http.MethodPost:
			_ = json.NewDecoder(req.Body).Decode(&followup)
			fmt.Fprint(w, `{"id":"52","channel_id":"20","type":0,"author":{"id":"3"}}`)
		default:
			t.Error("unexpected request", req.Method, req.URL.Path)
		}
	})
	if err := r.store.trackOwned(t.Context(), 20, 42, 7); err != nil {
		t.Fatal(err)
	}
	r.component(lobbyComponentEvent(t, client, 8, "lock", func(_ discord.InteractionResponseType, value discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		message := value.(discord.MessageCreate)
		if message.Content != ":x: You don't own this channel!" || message.Flags != discord.MessageFlagEphemeral {
			t.Error("owner rejection differs")
		}
		return nil
	}))
	r.component(lobbyComponentEvent(t, client, 7, "rename", func(kind discord.InteractionResponseType, value discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeModal || value.(discord.ModalCreate).Title != "Rename Channel" {
			t.Error("rename modal differs")
		}
		return nil
	}))
	r.component(lobbyComponentEvent(t, client, 7, "lock", func(kind discord.InteractionResponseType, _ discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeDeferredUpdateMessage {
			t.Error("button not acknowledged")
		}
		return nil
	}))
	r.workers.Wait()
	if followup.Content != ":lock: Channel locked." || followup.Flags != discord.MessageFlagEphemeral || update.Components == nil {
		t.Fatal("lock result differs")
	}
}

func TestLobbyRuntimeRenameModalEntryPoint(t *testing.T) {
	var renamed, reply string
	r, client := lobbyRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/channels/20" {
			var update struct{ Name string }
			_ = json.NewDecoder(req.Body).Decode(&update)
			renamed = update.Name
			fmt.Fprint(w, `{"id":"20","guild_id":"42","type":2,"name":"My Room"}`)
			return
		}
		var update discord.MessageUpdate
		_ = json.NewDecoder(req.Body).Decode(&update)
		reply = *update.Content
		fmt.Fprint(w, `{"id":"50","channel_id":"20","type":0,"author":{"id":"3"}}`)
	})
	if err := r.store.trackOwned(t.Context(), 20, 42, 7); err != nil {
		t.Fatal(err)
	}
	e := &events.ModalSubmitInteractionCreate{GenericEvent: events.NewGenericEvent(client, 0, 0)}
	input := `{"id":"55","application_id":"3","token":"fixture","guild_id":"42","member":{"user":{"id":"7"}},"data":{"custom_id":"lobby:20:name","components":[{"type":18,"label":"New Name","component":{"type":4,"custom_id":"name","style":1,"value":"My Room"}}]}}`
	if err := json.Unmarshal([]byte(input), &e.ModalSubmitInteraction); err != nil {
		t.Fatal(err)
	}
	e.Respond = func(kind discord.InteractionResponseType, value discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeDeferredCreateMessage || value.(discord.MessageCreate).Flags != discord.MessageFlagEphemeral {
			t.Error("rename reply not private")
		}
		return nil
	}
	r.rename(e)
	r.workers.Wait()
	if renamed != "My Room" || reply != ":white_check_mark: Renamed to **My Room**" {
		t.Fatal("modal fields or response differ", renamed, reply)
	}
}

func TestLobbyReloadSerializesRoomSettingsAndControls(t *testing.T) {
	r, _ := lobbyRuntimeFixture(t, nil)
	if err := r.store.trackOwned(t.Context(), 12, 42, 7); err != nil {
		t.Fatal(err)
	}
	control := r.store.control(12)
	r.Lock()
	for _, mu := range []*sync.Mutex{&r.ops, &r.store.mu, &control.mu} {
		if mu.TryLock() {
			mu.Unlock()
			t.Error("lobby write path open during reload")
		}
	}
	r.Unlock()
	for _, mu := range []*sync.Mutex{&r.ops, &r.store.mu, &control.mu} {
		if !mu.TryLock() {
			t.Fatal("reload left write path locked")
		}
		mu.Unlock()
	}
}

func TestMultiGuildLobbyReconciliation(t *testing.T) {
	production = true
	defer func() { production = false }()
	deleted := ""
	r, client := lobbyRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodDelete {
			deleted += req.URL.Path
			w.WriteHeader(204)
			return
		}
		fmt.Fprintf(w, `{"id":%q,"guild_id":"99","type":2,"name":"room"}`, strings.TrimPrefix(req.URL.Path, "/channels/"))
	})
	r.guild = func() snowflake.ID { return 0 }
	for _, id := range []snowflake.ID{20, 21, 22} {
		guild := snowflake.ID(99)
		if id == 22 {
			guild = 42
		}
		if err := r.store.trackOwned(t.Context(), id, guild, 7); err != nil {
			t.Fatal(err)
		}
	}
	r.ready.Add(1)
	r.reconcile(client)
	r.workers.Wait()
	if deleted != "" {
		t.Fatal("unavailable guild treated as empty")
	}
	client.Caches.AddGuild(discord.CacheGuild{ID: 99})
	occupied := snowflake.ID(21)
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 99, UserID: 7, ChannelID: &occupied})
	r.ready.Add(1)
	r.reconcile(client)
	r.workers.Wait()
	if deleted != "/channels/20" || !r.store.tracked(21) || !r.store.tracked(22) {
		t.Fatal("wrong room deleted", deleted)
	}
}
