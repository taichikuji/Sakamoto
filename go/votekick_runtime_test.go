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
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func voteRuntimeFixture(t *testing.T, handler http.HandlerFunc) (*votekickRuntime, *bot.Client) {
	t.Helper()
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	bans, err := newRejoinBans(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := &bot.Client{ApplicationID: 99, Rest: rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client()))), Caches: cache.New(cache.WithCaches(cache.FlagGuilds, cache.FlagVoiceStates, cache.FlagMembers))}
	r := newVotekickRuntime(t.Context(), func() snowflake.ID { return 42 }, bans)
	t.Cleanup(r.close)
	return r, client
}
func waitVoteCondition(t *testing.T, condition func() bool) {
	t.Helper()
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition did not complete")
}
func seedVoiceVoters(client *bot.Client) {
	channel, other := snowflake.ID(10), snowflake.ID(11)
	for _, id := range []snowflake.ID{1, 2, 3, 9} {
		client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: id, ChannelID: &channel})
		client.Caches.AddMember(discord.Member{GuildID: 42, User: discord.User{ID: id, Bot: id == 9}})
	}
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 4, ChannelID: &other})
	client.Caches.AddMember(discord.Member{GuildID: 42, User: discord.User{ID: 4}})
}
func voteStartEvent(t *testing.T, client *bot.Client, id int, respond events.InteractionResponderFunc) *events.ApplicationCommandInteractionCreate {
	t.Helper()
	e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(client, 0, 0), Respond: respond}
	input := fmt.Sprintf(`{"id":"%d","application_id":"99","token":"fixture","guild_id":"42","channel":{"id":"12","type":0},"member":{"user":{"id":"1","username":"Starter"},"permissions":"0"},"data":{"type":1,"name":"votekick","options":[{"type":6,"name":"member","value":"2"}],"resolved":{"members":{"2":{"roles":[],"permissions":"0"}},"users":{"2":{"id":"2","username":"Test member","bot":false}}}}}`, id)
	if err := json.Unmarshal([]byte(input), &e.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	return e
}
func voteClickEvent(t *testing.T, client *bot.Client, user int, choice string) *events.ComponentInteractionCreate {
	t.Helper()
	e := &events.ComponentInteractionCreate{GenericEvent: events.NewGenericEvent(client, 0, 0), Respond: func(kind discord.InteractionResponseType, _ discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeDeferredUpdateMessage {
			t.Error("ballot not acknowledged")
		}
		return nil
	}}
	input := fmt.Sprintf(`{"id":"88","application_id":"99","token":"fixture","guild_id":"42","member":{"user":{"id":"%d"}},"data":{"component_type":2,"custom_id":"votekick:77:%s"},"message":{"id":"50","channel_id":"12"}}`, user, choice)
	if err := json.Unmarshal([]byte(input), &e.ComponentInteraction); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestVotekickRuntimeBallotsResetInactivityAndCountOnCompletion(t *testing.T) {
	var mu sync.Mutex
	var last discord.Embed
	var denial discord.MessageCreate
	r, client := voteRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodGet {
			fmt.Fprint(w, `{"id":"50","channel_id":"12","type":0,"author":{"id":"99"}}`)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if req.Method == http.MethodPatch {
			var update discord.MessageUpdate
			_ = json.NewDecoder(req.Body).Decode(&update)
			if update.Embeds != nil {
				last = (*update.Embeds)[0]
			}
		} else {
			_ = json.NewDecoder(req.Body).Decode(&denial)
		}
		fmt.Fprint(w, `{"id":"50","channel_id":"12","type":0,"author":{"id":"99"}}`)
	})
	stats, err := newAnalytics(r.bans.db)
	if err != nil {
		t.Fatal(err)
	}
	activeAnalytics.Store(stats)
	defer func() { activeAnalytics.Store(nil); stats.close() }()
	seedVoiceVoters(client)
	r.ready.Store(true)
	r.inactivity = time.Hour
	e := voteStartEvent(t, client, 77, func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		message := data.(discord.MessageCreate)
		if kind != discord.InteractionResponseTypeCreateMessage || message.Flags != 0 || message.Embeds[0].Fields[0].Value != "2" {
			t.Error("initial public quorum/card differs")
		}
		return nil
	})
	r.start(t.Context(), e, e.Data.(discord.SlashCommandInteractionData))
	r.mu.Lock()
	v := r.byID[77]
	r.mu.Unlock()
	if v == nil || v.required != 2 || len(v.yes) != 0 {
		t.Fatal("missing vote or implicit yes")
	}
	rows, err := stats.stats(t.Context(), 30, time.Now())
	if err != nil || len(rows) != 0 {
		t.Fatal("unfinished command already counted")
	}
	initialEpoch := v.epoch
	r.component(voteClickEvent(t, client, 4, "yes"))
	r.workers.Wait()
	mu.Lock()
	if denial.Content != ":x: You must be in the original voice channel to vote." || denial.Flags != discord.MessageFlagEphemeral {
		t.Error("outside voter rejection differs")
	}
	mu.Unlock()
	if v.epoch != initialEpoch {
		t.Fatal("rejection extended inactivity")
	}
	r.component(voteClickEvent(t, client, 3, "no"))
	r.workers.Wait()
	v.mu.Lock()
	epoch := v.epoch
	v.mu.Unlock()
	if epoch == initialEpoch {
		t.Fatal("valid No did not refresh deadline")
	}
	r.expireVote(t.Context(), v, initialEpoch)
	v.mu.Lock()
	if v.ended || len(v.no) != 1 {
		t.Error("old expiry ended refreshed vote")
	}
	r.inactivity = 15 * time.Millisecond
	r.touchLocked(v)
	v.mu.Unlock()
	waitVoteCondition(t, func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.byID[77] == nil })
	r.workers.Wait()
	mu.Lock()
	if last.Title != "Votekick expired" || last.Fields[1].Value != "Yes: 0 · No: 1" || last.Footer != nil {
		t.Error("expiry card differs")
	}
	mu.Unlock()
	rows, err = stats.stats(t.Context(), 30, time.Now())
	if err != nil || len(rows) != 1 || rows[0].Success != 1 || rows[0].Failure != 0 {
		t.Fatal("completion analytics differ", rows, err)
	}
}
func TestVotekickRuntimeDecisionSimulatesByDefault(t *testing.T) {
	t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", "")
	var mu sync.Mutex
	var last discord.Embed
	destructive := 0
	r, client := voteRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.URL.Path == "/channels/10":
			fmt.Fprint(w, `{"id":"10","guild_id":"42","type":2,"name":"voice"}`)
		case req.Method == http.MethodGet:
			fmt.Fprint(w, `{"id":"50","channel_id":"12","type":0,"author":{"id":"99"}}`)
		case req.Method == http.MethodPatch && req.URL.Path == "/channels/12/messages/50":
			var update discord.MessageUpdate
			_ = json.NewDecoder(req.Body).Decode(&update)
			mu.Lock()
			last = (*update.Embeds)[0]
			mu.Unlock()
			fmt.Fprint(w, `{"id":"50","channel_id":"12","type":0,"author":{"id":"99"}}`)
		case req.Method == http.MethodPost:
			fmt.Fprint(w, `{"id":"51","channel_id":"12","type":0,"author":{"id":"99"}}`)
		default:
			mu.Lock()
			destructive++
			mu.Unlock()
			t.Error("real moderation request in simulation", req.Method, req.URL.Path)
		}
	})
	seedVoiceVoters(client)
	r.ready.Store(true)
	r.inactivity = time.Hour
	e := voteStartEvent(t, client, 77, func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	})
	r.start(t.Context(), e, e.Data.(discord.SlashCommandInteractionData))
	duplicate := voteStartEvent(t, client, 78, func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if message := data.(discord.MessageCreate); message.Content != ":x: A votekick for <@2> is already in progress." || message.Flags != discord.MessageFlagEphemeral {
			t.Error("duplicate start not rejected")
		}
		return nil
	})
	r.start(t.Context(), duplicate, duplicate.Data.(discord.SlashCommandInteractionData))
	r.component(voteClickEvent(t, client, 1, "yes"))
	r.workers.Wait()
	r.component(voteClickEvent(t, client, 3, "yes"))
	r.workers.Wait()
	mu.Lock()
	if last.Title != "Votekick passed (simulation)" || !strings.Contains(last.Description, "no member was moved") || destructive != 0 {
		t.Error("simulation result dishonest")
	}
	mu.Unlock()
	if cachedVoiceChannel(client, 42, 2) != 10 {
		t.Fatal("simulation changed member state")
	}
	if len(r.bans.pending()) != 0 {
		t.Fatal("simulation created a real cleanup obligation")
	}
	r.mu.Lock()
	remaining := len(r.votes)
	r.mu.Unlock()
	if remaining != 0 {
		t.Fatal("finished target reservation retained")
	}
}

func TestVotekickBanSchedulingReadinessRetryAndReplacement(t *testing.T) {
	r, _ := voteRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) { t.Error("unexpected Discord call") })
	api := &rejoinFixtureAPI{guild: 42, overwrite: discord.MemberPermissionOverwrite{UserID: 7, Allow: discord.PermissionConnect}}
	first, err := r.bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0))
	if err != nil {
		t.Fatal(err)
	}
	r.scheduleBan(api, first, 0)
	r.mu.Lock()
	count := len(r.banTimers)
	r.mu.Unlock()
	if count != 0 {
		t.Fatal("cleanup scheduled before readiness")
	}
	second, err := r.bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0))
	if err != nil {
		t.Fatal(err)
	}
	r.ready.Store(true)
	r.scheduleBan(api, second, time.Hour)
	r.scheduleBan(api, first, time.Millisecond)
	r.mu.Lock()
	current := r.banTimers[[2]snowflake.ID{20, 7}]
	r.mu.Unlock()
	if current == nil || current.record != second {
		t.Fatal("old scheduling replaced new record")
	}
	r.close()
	if len(r.bans.pending()) != 1 {
		t.Fatal("shutdown lost pending cleanup")
	}
	replacement, err := newRejoinBans(t.Context(), r.bans.db)
	if err != nil {
		t.Fatal(err)
	}
	resumed := newVotekickRuntime(t.Context(), func() snowflake.ID { return 42 }, replacement)
	defer resumed.close()
	resumed.ready.Store(true)
	resumed.retry = 15 * time.Millisecond
	api.failure = true
	resumed.scheduleBan(api, replacement.pending()[0], 0)
	waitVoteCondition(t, func() bool { resumed.mu.Lock(); defer resumed.mu.Unlock(); return len(resumed.banTimers) == 1 })
	waitVoteCondition(t, func() bool { return len(replacement.pending()) == 0 })
	resumed.workers.Wait()
	if !api.overwrite.Allow.Has(discord.PermissionConnect) {
		t.Fatal("restart/retry did not restore original permission")
	}
}
func TestEligibleVoiceHumansFetchesOnlyMissingMetadata(t *testing.T) {
	var lookups int
	r, client := voteRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		lookups++
		if req.URL.Path != "/guilds/42/members/3" {
			t.Error("unrelated member lookup")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"user":{"id":"3","username":"Voter"},"roles":[]}`)
	})
	_ = r
	seedVoiceVoters(client)
	client.Caches.RemoveMember(42, 3)
	for range 2 {
		count, err := eligibleVoiceHumans(context.Background(), client, 42, 10, 2, 1)
		if err != nil || count != 2 {
			t.Fatal("human quorum metadata incorrect", count, err)
		}
	}
	if lookups != 1 {
		t.Fatal("metadata not cached or bots counted")
	}
}

func TestVotekickDiscordRemovalAndCleanup(t *testing.T) {
	t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", "42")
	var mu sync.Mutex
	var actions []string
	r, client := voteRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req.Method + " " + req.URL.Path {
		case "PATCH /guilds/42/members/2":
			var body map[string]any
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if id, ok := body["channel_id"]; !ok || id != nil || len(body) != 1 {
				t.Errorf("expected explicit voice disconnect, got %v", body)
			}
			actions = append(actions, "disconnect")
			fmt.Fprint(w, `{"user":{"id":"2"}}`)
		case "GET /channels/10":
			overwrites := "[]"
			if len(actions) == 2 {
				overwrites = `[{"id":"2","type":1,"allow":"0","deny":"1048576"}]`
			}
			fmt.Fprintf(w, `{"id":"10","guild_id":"42","type":2,"name":"voice","permission_overwrites":%s}`, overwrites)
		case "PUT /channels/10/permissions/2":
			var body struct {
				Type        int
				Allow, Deny string
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Type != 1 || body.Allow != "0" || body.Deny != "1048576" {
				t.Errorf("unexpected overwrite %+v, %v", body, err)
			}
			actions = append(actions, "deny")
			w.WriteHeader(http.StatusNoContent)
		case "DELETE /channels/10/permissions/2":
			actions = append(actions, "restore")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("unexpected request", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	seedVoiceVoters(client)
	r.ready.Store(true)
	v := newVoiceVote(77, 42, 10, 2, 1, "Target", 1)
	if !r.reserve(v) {
		t.Fatal("cannot start vote")
	}
	r.ballot(t.Context(), voteClickEvent(t, client, 1, "yes"), v, true)
	if v.embed.Title != "Votekick passed" || len(r.bans.pending()) != 1 {
		t.Fatal("removal or cleanup intent missing", v.embed.Title)
	}
	r.close()
	// Simulate the deadline passing while the bot is offline.
	if _, err := r.bans.db.Exec("UPDATE votekick_bans SET expires_at=0"); err != nil {
		t.Fatal(err)
	}
	stored, err := newRejoinBans(t.Context(), r.bans.db)
	if err != nil {
		t.Fatal(err)
	}
	resumed := newVotekickRuntime(t.Context(), r.guild, stored)
	defer resumed.close()
	resumed.ready.Store(true)
	t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", "43")
	resumed.resumeBans(client)
	resumed.mu.Lock()
	count := len(resumed.banTimers)
	resumed.mu.Unlock()
	if count != 0 {
		t.Fatal("simulation must not consume real cleanup intent")
	}
	t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", "42")
	resumed.resumeBans(client)
	waitVoteCondition(t, func() bool { return len(stored.pending()) == 0 })
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(actions, ",") != "disconnect,deny,restore" {
		t.Error("unexpected moderation sequence", actions)
	}
}

func TestVoteRejectsMoveDuringMemberLookup(t *testing.T) {
	var c *bot.Client
	r, client := voteRuntimeFixture(t, func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/guilds/42/members/3" {
			moved := make(chan struct{})
			go func() {
				channel := snowflake.ID(11)
				for _, user := range []snowflake.ID{1, 2} {
					c.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: user, ChannelID: &channel})
				}
				close(moved)
			}()
			select {
			case <-moved:
			case <-time.After(300 * time.Millisecond):
				t.Error("voice state updates blocked by metadata lookup")
			}
			fmt.Fprint(w, `{"user":{"id":"3","username":"Voter"},"roles":[]}`)
			return
		}
		t.Errorf("unexpected vote request %s", req.URL.Path)
		fmt.Fprint(w, `{"id":"50","channel_id":"12","type":0,"author":{"id":"99"}}`)
	})
	c = client
	seedVoiceVoters(client)
	client.Caches.RemoveMember(42, 3)
	r.ready.Store(true)
	var reply discord.MessageCreate
	e := voteStartEvent(t, client, 77, func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		reply = data.(discord.MessageCreate)
		return nil
	})
	r.start(t.Context(), e, e.SlashCommandInteractionData())
	if reply.Flags != discord.MessageFlagEphemeral || len(reply.Embeds) > 0 || len(r.votes) > 0 {
		t.Fatal("vote created in an obsolete voice channel")
	}
}
