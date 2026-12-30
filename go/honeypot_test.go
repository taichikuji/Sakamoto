package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type honeypotFixtureAPI struct {
	ban, unban, delete    int
	bans, unbans, deletes int
}

func fixtureDiscordError(status int) error {
	if status == 0 {
		return nil
	}
	code := rest.JSONErrorCode(0)
	if status == 403 {
		code = 50013
	}
	return &rest.Error{Response: &http.Response{StatusCode: status}, Code: code, Message: "test\ndetails"}
}
func (a *honeypotFixtureAPI) AddBan(_, _ snowflake.ID, duration time.Duration, _ ...rest.RequestOpt) error {
	a.bans++
	if duration != time.Hour {
		panic("wrong deletion window")
	}
	return fixtureDiscordError(a.ban)
}
func (a *honeypotFixtureAPI) DeleteBan(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error {
	a.unbans++
	return fixtureDiscordError(a.unban)
}
func (a *honeypotFixtureAPI) DeleteMessage(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error {
	a.deletes++
	return fixtureDiscordError(a.delete)
}

func TestHoneypotMatchesPinnedPython(t *testing.T) {
	t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", "42")
	input, err := os.ReadFile("testdata/honeypot.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases struct {
		Command any
		Actions []struct {
			Name                  string
			Ban, Unban, Delete    int
			CanBan, Above         bool
			Outcome               string
			Bans, Unbans, Deletes int
		}
		Config []struct {
			Name                            string
			Log                             bool
			Channel                         int
			BotBan, View, Send, Attachments bool
			Text                            string
			Private, Success                bool
		}
	}
	if err = json.Unmarshal(input, &cases); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(honeypotCommand())
	var got any
	_ = json.Unmarshal(gotJSON, &got)
	if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(cases.Command)) {
		t.Fatalf("honeypot command payload differs: %s", gotJSON)
	}
	for _, tt := range cases.Actions {
		t.Run(tt.Name, func(t *testing.T) {
			api := &honeypotFixtureAPI{ban: tt.Ban, unban: tt.Unban, delete: tt.Delete}
			outcome := runHoneypotActions(t.Context(), api, 42, 11, 55, 7, func() banChecks { return banChecks{known: true, canBan: tt.CanBan, above: tt.Above} })
			if outcome != tt.Outcome || api.bans != tt.Bans || api.unbans != tt.Unbans || api.deletes != tt.Deletes {
				t.Fatalf("%q counts %d/%d/%d want %q counts %d/%d/%d", outcome, api.bans, api.unbans, api.deletes, tt.Outcome, tt.Bans, tt.Unbans, tt.Deletes)
			}
		})
	}
	for _, tt := range cases.Config {
		t.Run(tt.Name, func(t *testing.T) {
			db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			h, err := newHoneypot(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			permissions := discord.Permissions(0)
			if tt.BotBan {
				permissions |= discord.PermissionBanMembers
			}
			channel, everyone := discord.Permissions(0), discord.Permissions(0)
			if tt.View {
				channel |= discord.PermissionViewChannel
			}
			if tt.Send {
				channel |= discord.PermissionSendMessages
				everyone |= discord.PermissionSendMessages
			}
			if tt.Attachments {
				everyone |= discord.PermissionAttachFiles
			}
			text := ""
			success := false
			if tt.Channel != 0 {
				text = honeypotPermissionError(tt.Log, permissions, channel, everyone)
			}
			if text == "" {
				text, success, err = h.set(t.Context(), 42, snowflake.ID(tt.Channel), tt.Log)
			}
			if err != nil || text != tt.Text || success != tt.Success || !tt.Private {
				t.Fatalf("%q success=%t err=%v want %q success=%t", text, success, err, tt.Text, tt.Success)
			}
		})
	}
}

func TestHoneypotSettingsRaceAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dev.sqlite")
	db, err := openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := newHoneypot(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var successful atomic.Int32
	for _, log := range []bool{false, true} {
		wg.Go(func() {
			_, ok, err := h.set(t.Context(), 42, 11, log)
			if err != nil {
				t.Error(err)
			}
			if ok {
				successful.Add(1)
			}
		})
	}
	wg.Wait()
	if successful.Load() != 1 {
		t.Fatal("same channel became both bait and log")
	}
	_, _, _ = h.set(t.Context(), 42, 0, false)
	_, _, _ = h.set(t.Context(), 42, 0, true)
	_, _, _ = h.set(t.Context(), 42, 11, false)
	_, _, _ = h.set(t.Context(), 42, 12, true)
	db.Close()
	db, err = openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err = newHoneypot(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	channel, log := h.settings(42)
	if channel != 11 || log != 12 {
		t.Fatal("settings lost after restart")
	}
	// A message observed just before reconfiguration must not admit a
	// worker using the previous channel.
	if _, ok, err := h.set(t.Context(), 42, 13, false); err != nil || !ok {
		t.Fatal(err)
	}
	if h.begin(t.Context(), 42, 11, 7) {
		t.Fatal("stale honeypot channel still admits workers")
	}
	if _, ok, err := h.set(t.Context(), 42, 11, false); err != nil || !ok {
		t.Fatal(err)
	}
	var started atomic.Int32
	for range 20 {
		wg.Go(func() {
			if h.begin(t.Context(), 42, 11, 7) {
				started.Add(1)
			}
		})
	}
	wg.Wait()
	if started.Load() != 1 {
		t.Fatal("duplicate worker")
	}
	closed := make(chan struct{})
	go func() { h.close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("close did not wait for worker")
	case <-time.After(5 * time.Millisecond):
	}
	h.end(42, 7)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("close did not release worker")
	}
	if h.begin(t.Context(), 42, 11, 7) {
		t.Fatal("closed service accepted worker")
	}
}

func TestHoneypotExemptionsAndRoleDiagnosis(t *testing.T) {
	message := discord.Message{ChannelID: 11, Author: discord.User{ID: 7}, Member: &discord.Member{}, Type: discord.MessageTypeDefault}
	if !honeypotTrigger(message, 99, 11) {
		t.Fatal("ordinary member exempted")
	}
	message.Member.RoleIDs = []snowflake.ID{8} // Elevated roles do not exempt a human member.
	if !honeypotTrigger(message, 99, 11) {
		t.Fatal("admin incorrectly exempted")
	}
	if honeypotTrigger(message, 7, 11) {
		t.Fatal("server owner not exempt")
	}
	message.Author.Bot = true
	if honeypotTrigger(message, 99, 11) {
		t.Fatal("bot not exempt")
	}
	message.Author.Bot = false
	message.Member = nil
	if honeypotTrigger(message, 99, 11) {
		t.Fatal("nonmember accepted")
	}
	message.Member = &discord.Member{}
	message.Type = discord.MessageTypeUserJoin
	if honeypotTrigger(message, 99, 11) {
		t.Fatal("system event accepted")
	}
	message.Type = discord.MessageTypeReply
	if !honeypotTrigger(message, 99, 11) {
		t.Fatal("reply ignored")
	}
	g := &discord.RestGuild{Guild: discord.Guild{ID: 42, OwnerID: 99}, Roles: []discord.Role{{ID: 42}, {ID: 8, Position: 2, Permissions: discord.PermissionBanMembers}, {ID: 9, Position: 2}}}
	bot := discord.Member{User: discord.User{ID: 3}, RoleIDs: []snowflake.ID{8}}
	checks := honeypotRoleChecks(g, bot, []snowflake.ID{9})
	if !checks.canBan || !checks.above {
		t.Fatal("same-position role ID ordering differs")
	}
	bot.RoleIDs = []snowflake.ID{9}
	checks = honeypotRoleChecks(g, bot, []snowflake.ID{8})
	if checks.canBan || checks.above {
		t.Fatal("permission/role diagnosis differs")
	}
}

type cancelAfterBan struct {
	honeypotAPI
	cancel context.CancelFunc
}

func (c *cancelAfterBan) AddBan(guild, user snowflake.ID, window time.Duration, opts ...rest.RequestOpt) error {
	err := c.honeypotAPI.AddBan(guild, user, window, opts...)
	c.cancel()
	return err
}
func TestHoneypotCancellationStillAttemptsUnban(t *testing.T) {
	t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", "42")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.WriteHeader(204)
	}))
	defer server.Close()
	restAPI := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
	proxy := &cancelAfterBan{honeypotAPI: restAPI, cancel: cancel}
	_ = runHoneypotActions(ctx, proxy, 42, 11, 55, 7, func() banChecks { return banChecks{} })
	if len(requests) != 3 || requests[1] != "DELETE /guilds/42/bans/7" || requests[2] != "DELETE /channels/11/messages/55" {
		t.Fatal("cleanup used cancelled context", requests)
	}
}

func TestHoneypotClearThroughEntryPoint(t *testing.T) {
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h, err := newHoneypot(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	var text string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var update discord.MessageUpdate
		_ = json.NewDecoder(r.Body).Decode(&update)
		text = *update.Content
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"55","channel_id":"11","type":0,"author":{"id":"3"}}`)
	}))
	defer server.Close()
	api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
	e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(&bot.Client{Rest: api}, 0, 0)}
	if err = json.Unmarshal([]byte(`{"application_id":"3","token":"fixture","guild_id":"42","member":{"user":{"id":"7"},"permissions":"8"},"data":{"type":1,"name":"honeypot","options":[{"type":1,"name":"set"}]}}`), &e.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	e.Respond = func(_ discord.InteractionResponseType, value discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if value.(discord.MessageCreate).Flags != discord.MessageFlagEphemeral {
			t.Error("not private")
		}
		return nil
	}
	configureHoneypotChannel(t.Context(), e, e.Data.(discord.SlashCommandInteractionData), h)
	if text != ":white_check_mark: Honeypot cleared." {
		t.Fatal(text)
	}
}

func TestHoneypotUsesGuildPermissionsAndChannelOverwrites(t *testing.T) {
	base := discord.PermissionViewChannel | discord.PermissionSendMessages | discord.PermissionAttachFiles
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/guilds/42" {
			fmt.Fprintf(w, `{"id":"42","owner_id":"99","roles":[{"id":"42","permissions":%q},{"id":"8","permissions":%q}]}`, fmt.Sprint(uint64(base)), fmt.Sprint(uint64(discord.PermissionBanMembers)))
			return
		}
		fmt.Fprint(w, `{"user":{"id":"3"},"roles":["8"]}`)
	}))
	defer server.Close()
	api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
	for _, tt := range []struct {
		name, id string
		kind     int
		deny     discord.Permissions
		want     string
	}{{"permitted", "42", 0, 0, ""}, {"everyone attachments", "42", 0, discord.PermissionAttachFiles, ":x: Everyone needs Send Messages and Attach Files permissions."}, {"bot view", "3", 1, discord.PermissionViewChannel, ":x: Sakamoto needs View Channel permission."}} {
		t.Run(tt.name, func(t *testing.T) {
			var channel discord.GuildTextChannel
			input := fmt.Sprintf(`{"id":"11","guild_id":"42","type":0,"name":"bait","permission_overwrites":[{"id":%q,"type":%d,"allow":"0","deny":%q}]}`, tt.id, tt.kind, fmt.Sprint(uint64(tt.deny)))
			if err := json.Unmarshal([]byte(input), &channel); err != nil {
				t.Fatal(err)
			}
			guild, bot, everyone, err := honeypotPermissions(t.Context(), api, 42, 3, channel)
			if err != nil {
				t.Fatal(err)
			}
			if got := honeypotPermissionError(false, guild, bot, everyone); got != tt.want {
				t.Fatalf("%q want %q", got, tt.want)
			}
		})
	}
}

func TestHoneypotDiscordActionsRequireExplicitGuild(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, req.Method+" "+req.URL.Path)
		if req.Method == http.MethodPut {
			var body struct {
				Seconds int `json:"delete_message_seconds"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Seconds != 3600 {
				t.Error("one-hour cleanup not requested", body, err)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
	for _, guild := range []string{"", "0", "43", "42"} {
		t.Setenv("SAKAMOTO_GO_MODERATION_GUILD_ID", guild)
		outcome := runHoneypotActions(t.Context(), api, 42, 11, 55, 7, func() banChecks { return banChecks{} })
		mu.Lock()
		if guild == "42" {
			if outcome != "Softbanned; recent messages removed." || !reflect.DeepEqual(requests, []string{"PUT /guilds/42/bans/7", "DELETE /guilds/42/bans/7", "DELETE /channels/11/messages/55"}) {
				t.Error("unexpected softban sequence", requests, outcome)
			}
		} else if len(requests) != 0 || outcome != "SIMULATION: no member was banned and no messages were removed." {
			t.Error("expected simulation for unapproved guild", requests, outcome)
		}
		mu.Unlock()
	}
}

func TestClosedHoneypotRejectsDelayedSettings(t *testing.T) {
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old, err := newHoneypot(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	old.close()
	if _, changed, err := old.set(t.Context(), 42, 11, false); changed || err == nil {
		t.Fatal("retired generation changed persistent settings")
	}
}
