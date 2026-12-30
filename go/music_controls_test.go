//go:build voicesmoke

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

type musicTestAPI struct {
	sourceURL string
	mu        sync.Mutex
	updates   []struct {
		path string
		data discord.MessageUpdate
	}
	replies chan string
}

func musicCommandEvent(t *testing.T, client *bot.Client, command, token string, respond func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error) *events.ApplicationCommandInteractionCreate {
	t.Helper()
	e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(client, 0, 0), Respond: respond}
	options := "[]"
	if command == "play" {
		options = fmt.Sprintf(`[{"type":3,"name":"query","value":%q}]`, "https://page.test/"+token)
	}
	raw := fmt.Sprintf(`{"application_id":"99","token":%q,"guild_id":"42","channel":{"id":"44","type":0},"member":{"user":{"id":"7"},"permissions":"0"},"data":{"type":1,"name":%q,"options":%s}}`, token, command, options)
	if err := json.Unmarshal([]byte(raw), &e.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	return e
}
func musicControlEvent(t *testing.T, client *bot.Client, view, action string, user snowflake.ID, respond func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error) *events.ComponentInteractionCreate {
	t.Helper()
	e := &events.ComponentInteractionCreate{GenericEvent: events.NewGenericEvent(client, 0, 0), Respond: respond}
	raw := fmt.Sprintf(`{"application_id":"99","token":"component","guild_id":"42","channel":{"id":"44","type":0},"member":{"user":{"id":"%s"},"permissions":"0"},"data":{"component_type":2,"custom_id":%q},"message":{"id":"201","channel_id":"44"}}`, user, "music:"+view+":"+action)
	if err := json.Unmarshal([]byte(raw), &e.ComponentInteraction); err != nil {
		t.Fatal(err)
	}
	return e
}
func musicControlFixture(t *testing.T) (*musicPlayback, *bot.Client, *musicTestAPI, *atomic.Int32) {
	t.Helper()
	wav, err := exec.Command("ffmpeg", "-v", "error", "-stream_loop", "30", "-i", "test-chime.wav", "-t", "8", "-f", "wav", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(wav) }))
	t.Cleanup(provider.Close)
	metadata, _ := json.Marshal(musicMetadata{URL: provider.URL, Duration: json.RawMessage(`60`), Title: ptrMusicTest("Track")})
	binary, _ := extractorFixture(t, fmt.Sprintf("printf '%%s' '%s'\n", metadata))
	api := &musicTestAPI{replies: make(chan string, 20), sourceURL: provider.URL}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPatch {
			var update discord.MessageUpdate
			if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
				t.Error(err)
			}
			api.mu.Lock()
			api.updates = append(api.updates, struct {
				path string
				data discord.MessageUpdate
			}{r.URL.Path, update})
			api.mu.Unlock()
			if update.Content != nil {
				api.replies <- *update.Content
			}
		} else if r.Method == http.MethodPost {
			var message discord.MessageCreate
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
				t.Error(err)
			}
			if message.AllowedMentions == nil || len(message.AllowedMentions.Parse) != 0 {
				t.Error("next-track announcement permits mentions")
			}
			api.replies <- message.Content
		} else if r.Method != http.MethodGet {
			t.Errorf("unexpected REST operation %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"id":"201","channel_id":"44"}`)
	}))
	t.Cleanup(server.Close)
	client := &bot.Client{Rest: rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client()))), Caches: cache.New(cache.WithCaches(cache.FlagChannels, cache.FlagVoiceStates))}
	var channel discord.GuildVoiceChannel
	if err := json.Unmarshal([]byte(`{"id":"43","guild_id":"42","type":2}`), &channel); err != nil {
		t.Fatal(err)
	}
	client.Caches.AddChannel(channel)
	id := snowflake.ID(43)
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 7, ChannelID: &id})
	sources := newMusicSources(t.Context(), binary)
	t.Cleanup(sources.close)
	m := newMusicPlayback(t.Context(), &voiceTestSession{}, sources)
	m.http = provider.Client()
	opens := &atomic.Int32{}
	m.newConn = func(*bot.Client, snowflake.ID) voice.Conn { opens.Add(1); return &testToneConn{ready: true} }
	t.Cleanup(m.close)
	return m, client, api, opens
}
func ptrMusicTest(text string) *string { return &text }
func expectMusicReply(t *testing.T, api *musicTestAPI, want string) {
	t.Helper()
	select {
	case text := <-api.replies:
		if text != want {
			t.Fatalf("reply=%q want %q", text, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reply never completed")
	}
}
func TestMusicPlayQueueControlsAndStopThroughInteractions(t *testing.T) {
	m, client, api, opens := musicControlFixture(t)
	publicDefer := func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeDeferredCreateMessage || data != nil {
			t.Errorf("public defer changed: %v %#v", kind, data)
		}
		return nil
	}
	first := musicCommandEvent(t, client, "play", "first", publicDefer)
	handleMusic(t.Context(), first, 42, first.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
	second := musicCommandEvent(t, client, "play", "second", publicDefer)
	handleMusic(t.Context(), second, 42, second.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":ballot_box_with_check: Added to queue: **Track** [1:00]")
	if opens.Load() != 1 {
		t.Fatal("duplicate playback connection")
	}
	queue := musicCommandEvent(t, client, "queue", "queue", func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		message := data.(discord.MessageCreate)
		if kind != discord.InteractionResponseTypeCreateMessage || message.Flags != 0 || len(message.Components) != 1 || !strings.Contains(message.Embeds[0].Description, "Up Next") {
			t.Errorf("queue presentation differs: %#v", message)
		}
		return nil
	})
	ok, err := m.showQueue(queue)
	if err != nil || !ok {
		t.Fatal(err)
	}
	m.mu.Lock()
	var view *musicView
	for _, v := range m.views {
		view = v
	}
	epoch := view.epoch
	m.mu.Unlock()
	for i := range 2 {
		action := musicControlEvent(t, client, view.id, "pause", 7, func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			update := data.(discord.MessageUpdate)
			if kind != discord.InteractionResponseTypeUpdateMessage || update.Embeds == nil {
				t.Error("pause did not edit the same message")
			}
			paused := strings.Contains((*update.Embeds)[0].Description, "**Paused**")
			if paused != (i == 0) {
				t.Error("pause/resume embed differs")
			}
			return nil
		})
		m.component(action, 42)
	}
	m.expireView(view, epoch)
	m.mu.Lock()
	retained := m.views[view.id] == view
	m.mu.Unlock()
	if !retained {
		t.Fatal("stale timeout removed refreshed controls")
	}
	wrong := musicControlEvent(t, client, view.id, "shuffle", 8, func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		message := data.(discord.MessageCreate)
		if message.Flags != discord.MessageFlagEphemeral || message.Content != ":x: You need to be in a voice channel to use this command." {
			t.Error("control permission/visibility changed")
		}
		return nil
	})
	m.component(wrong, 42)
	stop := musicControlEvent(t, client, view.id, "stop", 7, publicDefer)
	m.component(stop, 42)
	expectMusicReply(t, api, ":stop_button: Stopped and disconnected.")
	if m.currentRun() != nil {
		t.Fatal("stop retained playback session")
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	last := api.updates[len(api.updates)-1]
	if last.path != "/channels/44/messages/201" || last.data.Components == nil || last.data.Embeds == nil || (*last.data.Embeds)[0].Description != "The music queue is empty." {
		t.Fatal("stop edited another message or retained tracks")
	}
	encoded, _ := json.Marshal(*last.data.Components)
	if strings.Count(string(encoded), `"disabled":true`) != 4 {
		t.Fatalf("stop left controls active: %s", encoded)
	}
}

func TestMusicControlsAndNewRequestsFollowBotMoveWithoutAnotherPlayer(t *testing.T) {
	m, client, api, opens := musicControlFixture(t)
	client.Caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: 9}})
	ack := func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeDeferredCreateMessage || data != nil {
			t.Error("public defer changed")
		}
		return nil
	}
	first := musicCommandEvent(t, client, "play", "first", ack)
	handleMusic(t.Context(), first, 42, first.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
	run := m.currentRun()
	queue := musicCommandEvent(t, client, "queue", "queue", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	})
	if ok, err := m.showQueue(queue); !ok || err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	var view *musicView
	for _, v := range m.views {
		view = v
	}
	m.mu.Unlock()
	channel := snowflake.ID(45)
	var destination discord.GuildVoiceChannel
	if err := json.Unmarshal([]byte(`{"id":"45","guild_id":"42","type":2}`), &destination); err != nil {
		t.Fatal(err)
	}
	client.Caches.AddChannel(destination)
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 8, ChannelID: &channel})
	dispatchMusicBotMove(t, client, m.slot, 43, 45)
	if run.ctx.Err() != nil || m.currentRun() != run || run.voiceChannel() != 45 {
		t.Fatal("populated move stopped or replaced playback")
	}
	rejected := false
	wrong := musicControlEvent(t, client, view.id, "pause", 7, func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		msg := data.(discord.MessageCreate)
		rejected = msg.Flags == discord.MessageFlagEphemeral && msg.Content == ":x: You must be in the same voice channel as the bot to use this command."
		return nil
	})
	m.component(wrong, 42)
	if !rejected {
		t.Fatal("old channel could control moved bot")
	}
	client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 7, ChannelID: &channel})
	second := musicCommandEvent(t, client, "play", "second", ack)
	handleMusic(t.Context(), second, 42, second.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":ballot_box_with_check: Added to queue: **Track** [1:00]")
	stop := musicControlEvent(t, client, view.id, "stop", 7, ack)
	m.component(stop, 42)
	expectMusicReply(t, api, ":stop_button: Stopped and disconnected.")
	if opens.Load() != 1 || m.currentRun() != nil {
		t.Fatal("move duplicated player or stop failed")
	}
}

func TestMusicQueueEmptyIsPublicWithoutVoice(t *testing.T) {
	m, client, _, _ := musicControlFixture(t)
	client.Caches.RemoveVoiceState(42, 7)
	called := false
	e := musicCommandEvent(t, client, "queue", "empty", func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		message := data.(discord.MessageCreate)
		if message.Content != "The music queue is empty." || message.Flags != 0 {
			t.Error("empty queue contract changed")
		}
		called = true
		return nil
	})
	ok, err := m.showQueue(e)
	if ok || err != nil || !called {
		t.Fatal("empty queue outcome differs")
	}
}

func TestMusicSlashSkipDefaultAndBoundsThroughInteractions(t *testing.T) {
	m, client, api, opens := musicControlFixture(t)
	ack := func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	}
	for i, token := range []string{"first", "second"} {
		e := musicCommandEvent(t, client, "play", token, ack)
		handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
		want := ":notes: Now playing: **Track** [1:00]"
		if i == 1 {
			want = ":ballot_box_with_check: Added to queue: **Track** [1:00]"
		}
		expectMusicReply(t, api, want)
	}
	invalid := musicCommandEvent(t, client, "skip", "invalid", func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		message := data.(discord.MessageCreate)
		if kind != discord.InteractionResponseTypeCreateMessage || message.Flags != discord.MessageFlagEphemeral || message.Content != ":x: You can skip up to 2 tracks, including the current one." {
			t.Error("skip bound reply differs")
		}
		return nil
	})
	var data discord.SlashCommandInteractionData
	if err := json.Unmarshal([]byte(`{"type":1,"name":"skip","options":[{"type":4,"name":"amount","value":3}]}`), &data); err != nil {
		t.Fatal(err)
	}
	handleMusic(t.Context(), invalid, 42, data, m)
	called := false
	valid := musicCommandEvent(t, client, "skip", "valid", func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		message := data.(discord.MessageCreate)
		if kind != discord.InteractionResponseTypeCreateMessage || message.Flags != 0 || message.Content != ":track_next: Skipped." {
			t.Error("default skip response differs")
		}
		called = true
		return nil
	})
	handleMusic(t.Context(), valid, 42, valid.SlashCommandInteractionData(), m)
	if !called {
		t.Fatal("skip did not respond")
	}
	expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
	if opens.Load() != 1 {
		t.Fatal("skip created a second connection")
	}
}

func TestMusicPauseLongerThanReadTimeoutResumesSameTrack(t *testing.T) {
	m, client, api, _ := musicControlFixture(t)
	var frames atomic.Int32
	m.newConn = func(*bot.Client, snowflake.ID) voice.Conn {
		conn := &testToneConn{ready: true}
		conn.udp.write = func(frame []byte) (int, error) { frames.Add(1); return len(frame), nil }
		return conn
	}
	e := musicCommandEvent(t, client, "play", "long-pause", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	})
	handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
	run := m.currentRun()
	if !run.togglePause() {
		t.Fatal("pause refused")
	}
	time.Sleep(16 * time.Second)
	current, _, paused := run.snapshot()
	if run.ctx.Err() != nil || current == nil || !paused {
		t.Fatal("deliberate pause tripped a source read deadline")
	}
	before := frames.Load()
	if !run.togglePause() {
		t.Fatal("resume refused")
	}
	deadline := time.Now().Add(time.Second)
	for frames.Load() == before && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if frames.Load() == before {
		t.Fatal("same track did not resume after pause")
	}
}

func TestMusicControlExpiryDisablesOnlyItsCard(t *testing.T) {
	m, client, api, _ := musicControlFixture(t)
	e := musicCommandEvent(t, client, "play", "expiry", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	})
	handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
	queue := musicCommandEvent(t, client, "queue", "queue", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	})
	if ok, err := m.showQueue(queue); !ok || err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	var view *musicView
	for _, v := range m.views {
		view = v
	}
	epoch := view.epoch
	m.mu.Unlock()
	m.expireView(view, epoch)
	if run := m.currentRun(); run == nil || run.ctx.Err() != nil {
		t.Fatal("control expiry stopped live playback")
	}
	m.mu.Lock()
	remaining := len(m.views)
	timer := view.timer
	m.mu.Unlock()
	if remaining != 0 || timer != nil {
		t.Fatal("expired controls retained a timer/view")
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	last := api.updates[len(api.updates)-1]
	if last.path != "/channels/44/messages/201" || last.data.Components == nil || last.data.Embeds != nil {
		t.Fatal("expiry changed another card or snapshot")
	}
	encoded, _ := json.Marshal(*last.data.Components)
	if strings.Count(string(encoded), `"disabled":true`) != 4 {
		t.Fatalf("expiry left buttons active: %s", encoded)
	}
}

func TestFailedPlayAcknowledgementDoesNotJoinOrBlockNextRequest(t *testing.T) {
	m, client, api, opens := musicControlFixture(t)
	e := musicCommandEvent(t, client, "play", "failed-ack", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return errors.New("interaction acknowledgement failed")
	})
	handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
	deadline := time.Now().Add(time.Second)
	for m.currentRun() != nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if m.currentRun() != nil || opens.Load() != 0 {
		t.Fatal("failed acknowledgement joined or retained a session")
	}
	m.sources.mu.Lock()
	lookups := len(m.sources.lookups)
	cached := len(m.sources.cache)
	m.sources.mu.Unlock()
	if lookups != 0 || cached != 0 {
		t.Fatal("failed acknowledgement started source work")
	}
	next := musicCommandEvent(t, client, "play", "next", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	})
	handleMusic(t.Context(), next, 42, next.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
	if opens.Load() != 1 {
		t.Fatal("replacement request created a duplicate connection")
	}
}
