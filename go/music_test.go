//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestDirectAudioURL(t *testing.T) {
	for _, query := range []string{"", "words", "file:///etc/passwd", "ftp://example.com/a", "https://user:password@example.com/a"} {
		if _, err := directAudioURL(query); err == nil {
			t.Errorf("accepted %q", query)
		}
	}
	if _, err := directAudioURL(" https://example.com/music.mp3?signature=secret "); err != nil {
		t.Fatal(err)
	}
}

func TestMusicCommandPreflight(t *testing.T) {
	for _, tt := range []struct {
		name, command, query, want string
		inVoice                    bool
		active                     snowflake.ID
	}{
		{"empty before voice", "play", "", "provide a search term", false, 0},
		{"play outside voice", "play", "https://example.com/a.mp3", "need to be in a voice channel", false, 0},
		{"stop outside voice", "stop", "", "need to be in a voice channel", false, 0},
		{"no session", "stop", "", "not connected", true, 0},
		{"wrong stop channel", "stop", "", "same voice channel", true, 99},
		{"wrong play channel", "play", "https://example.com/a.mp3", "another voice channel", true, 99},
		{"local probe running", "play", "https://example.com/a.mp3", "local voice test", true, 43},
	} {
		t.Run(tt.name, func(t *testing.T) {
			caches := cache.New(cache.WithCaches(cache.FlagGuilds, cache.FlagChannels, cache.FlagVoiceStates))
			channel := snowflake.ID(43)
			var voiceChannel discord.GuildVoiceChannel
			if err := json.Unmarshal([]byte(`{"id":"43","guild_id":"42","type":2}`), &voiceChannel); err != nil {
				t.Fatal(err)
			}
			caches.AddChannel(voiceChannel)
			if tt.inVoice {
				caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 7, ChannelID: &channel})
			}
			e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(&bot.Client{Caches: caches}, 0, 0)}
			input := fmt.Sprintf(`{"guild_id":"42","channel":{"id":"44","type":0},"member":{"user":{"id":"7"},"permissions":"0"},"data":{"type":1,"name":%q,"options":[{"type":3,"name":"query","value":%q}]}}`, tt.command, tt.query)
			if err := json.Unmarshal([]byte(input), &e.ApplicationCommandInteraction); err != nil {
				t.Fatal(err)
			}
			replied := false
			e.Respond = func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				msg := data.(discord.MessageCreate)
				if !strings.Contains(msg.Content, tt.want) || msg.Flags != discord.MessageFlagEphemeral {
					t.Fatalf("response = %#v", msg)
				}
				replied = true
				return nil
			}
			var session voiceTestSession
			if tt.active != 0 {
				ctx, _ := session.begin(context.Background(), tt.active)
				defer session.end(ctx)
			}
			m := newMusicPlayback(t.Context(), &session, nil)
			defer m.close()
			handleMusic(context.Background(), e, 42, e.SlashCommandInteractionData(), m)
			if !replied {
				t.Fatal("no error response")
			}
		})
	}
}

func TestStopDuringURLLoadingDoesNotJoin(t *testing.T) {
	requested := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(requested); <-r.Context().Done() }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		finished <- playAudioURL(ctx, srv.Client(), srv.URL, func() (voice.Conn, error) { t.Error("joined after cancellation"); return nil, context.Canceled }, 43, nil)
	}()
	select {
	case <-requested:
	case <-time.After(time.Second):
		t.Fatal("source never requested")
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("loading worker did not stop")
	}
}

func TestStaleStopDoesNotCancelReplacement(t *testing.T) {
	var session voiceTestSession
	first, _ := session.begin(context.Background(), 43)
	_, oldDone := session.current()
	session.end(first)
	second, _ := session.begin(context.Background(), 43)
	defer session.end(second)
	if session.stopIfCurrent(43, oldDone) || second.Err() != nil {
		t.Fatal("stale stop cancelled replacement")
	}
}

func TestMusicLeavesOnlyWhenPlaybackChannelIsEmpty(t *testing.T) {
	for _, tt := range []struct {
		name                                    string
		cachedMember, eventGuild, before, after snowflake.ID
		stop                                    bool
	}{
		{"last member left", 0, 42, 43, 0, true},
		{"another member stays", 8, 42, 43, 0, false},
		{"stale leave after rejoin", 7, 42, 43, 0, false},
		{"other guild", 0, 99, 43, 0, false},
		{"other channel", 0, 42, 44, 0, false},
		{"mute update", 0, 42, 43, 43, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			caches := cache.New(cache.WithCaches(cache.FlagVoiceStates))
			caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: 9}})
			channel := snowflake.ID(43)
			caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 9, ChannelID: &channel})
			if tt.cachedMember != 0 {
				caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: tt.cachedMember, ChannelID: &channel})
			}
			var session voiceTestSession
			play, _ := session.begin(t.Context(), channel)
			defer session.end(play)
			e := &events.GuildVoiceStateUpdate{GenericGuildVoiceState: &events.GenericGuildVoiceState{
				GenericEvent: events.NewGenericEvent(&bot.Client{Caches: caches}, 0, 0),
				VoiceState:   discord.VoiceState{GuildID: tt.eventGuild, UserID: 7},
			}, OldVoiceState: discord.VoiceState{GuildID: tt.eventGuild, UserID: 7, ChannelID: &tt.before}}
			if tt.after != 0 {
				e.VoiceState.ChannelID = &tt.after
			}
			handleMusicVoiceState(t.Context(), e, 42, &session)
			if (play.Err() != nil) != tt.stop {
				t.Fatalf("cancelled=%t, want %t", play.Err() != nil, tt.stop)
			}
		})
	}
}

func dispatchMusicBotMove(t *testing.T, client *bot.Client, slot *voiceTestSession, before, after snowflake.ID) {
	t.Helper()
	state := discord.VoiceState{GuildID: 42, UserID: client.ID()}
	if after != 0 {
		state.ChannelID = &after
		client.Caches.AddVoiceState(state)
	} else {
		client.Caches.RemoveVoiceState(42, client.ID())
	}
	e := &events.GuildVoiceStateUpdate{GenericGuildVoiceState: &events.GenericGuildVoiceState{
		GenericEvent: events.NewGenericEvent(client, 0, 0), VoiceState: state,
	}, OldVoiceState: discord.VoiceState{GuildID: 42, UserID: client.ID(), ChannelID: &before}}
	handleMusicVoiceState(t.Context(), e, 42, slot)
}

func TestMusicBotMoveFollowsOccupiedChannelAndCleansEmptyOrDisconnected(t *testing.T) {
	for _, tt := range []struct {
		name          string
		after, member snowflake.ID
		stop          bool
	}{
		{"occupied destination", 45, 8, false},
		{"empty destination", 45, 0, true},
		{"forced disconnect with listeners left behind", 0, 7, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			caches := cache.New(cache.WithCaches(cache.FlagVoiceStates))
			caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: 9}})
			if tt.member != 0 {
				channel := tt.after
				if channel == 0 {
					channel = 43
				}
				caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: tt.member, ChannelID: &channel})
			}
			var slot voiceTestSession
			play, _ := slot.begin(t.Context(), 43)
			defer slot.end(play)
			dispatchMusicBotMove(t, &bot.Client{Caches: caches}, &slot, 43, tt.after)
			if (play.Err() != nil) != tt.stop {
				t.Fatalf("cancelled=%t, want %t", play.Err() != nil, tt.stop)
			}
			if channel, _ := slot.current(); tt.after != 0 && channel != tt.after {
				t.Fatal("session retained previous channel")
			}
		})
	}
}

func TestMusicStaleBotMoveCannotMoveOrCancelReplacement(t *testing.T) {
	caches := cache.New(cache.WithCaches(cache.FlagVoiceStates))
	caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: 9}})
	channel := snowflake.ID(43)
	caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 9, ChannelID: &channel})
	var slot voiceTestSession
	first, _ := slot.begin(t.Context(), channel)
	_, old := slot.current()
	slot.end(first)
	second, _ := slot.begin(t.Context(), channel)
	defer slot.end(second)
	if slot.moveIfCurrent(43, 45, old) || slot.cancelIfCurrent(old) || second.Err() != nil {
		t.Fatal("old run moved replacement")
	}
	// An obsolete gateway event disagrees with the fresh cache of the rejoin.
	state := discord.VoiceState{GuildID: 42, UserID: 9, ChannelID: new(snowflake.ID(45))}
	e := &events.GuildVoiceStateUpdate{GenericGuildVoiceState: &events.GenericGuildVoiceState{GenericEvent: events.NewGenericEvent(&bot.Client{Caches: caches}, 0, 0), VoiceState: state}, OldVoiceState: discord.VoiceState{GuildID: 42, UserID: 9, ChannelID: &channel}}
	handleMusicVoiceState(t.Context(), e, 42, &slot)
	if got, _ := slot.current(); got != 43 || second.Err() != nil {
		t.Fatal("stale event affected replacement")
	}
}

func musicCommandFixture(t *testing.T, updates chan<- discord.MessageUpdate) *events.ApplicationCommandInteractionCreate {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/webhooks/99/fixture/messages/@original" {
			t.Errorf("unexpected Discord operation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var update discord.MessageUpdate
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			t.Error(err)
		}
		updates <- update
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"101","channel_id":"44"}`)
	}))
	t.Cleanup(server.Close)
	caches := cache.New(cache.WithCaches(cache.FlagVoiceStates, cache.FlagChannels))
	channel := snowflake.ID(43)
	caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 7, ChannelID: &channel})
	var vc discord.GuildVoiceChannel
	if err := json.Unmarshal([]byte(`{"id":"43","guild_id":"42","type":2}`), &vc); err != nil {
		t.Fatal(err)
	}
	caches.AddChannel(vc)
	api := rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))
	e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(&bot.Client{Caches: caches, Rest: api}, 0, 0)}
	if err := json.Unmarshal([]byte(`{"application_id":"99","token":"fixture","guild_id":"42","channel":{"id":"44","type":0},"member":{"user":{"id":"7"},"permissions":"0"},"data":{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"https://requested.test/a"}]}}`), &e.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	e.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeDeferredCreateMessage || data != nil {
			t.Errorf("defer changed visibility: %v %#v", kind, data)
		}
		return nil
	}
	return e
}

func TestMusicExtractionFailuresRetainOriginalPublicResponse(t *testing.T) {
	for _, tt := range []struct{ changed, valid bool }{{false, false}, {true, true}, {true, false}} {
		t.Run(fmt.Sprintf("changed_channel=%t/valid_source=%t", tt.changed, tt.valid), func(t *testing.T) {
			body := "printf '%s' '{}'\n"
			want := ":x: Failed to retrieve audio."
			if tt.valid {
				body = "printf '%s' '{\"url\":\"https://stream.test/a\"}'\n"
			}
			if tt.changed {
				want = ":x: You changed voice channels. Try the command again."
			}
			binary, _ := extractorFixture(t, body)
			sources := newMusicSources(t.Context(), binary)
			defer sources.close()
			updates := make(chan discord.MessageUpdate, 1)
			e := musicCommandFixture(t, updates)
			var session voiceTestSession
			if tt.changed {
				respond := e.Respond
				e.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, opts ...rest.RequestOpt) error {
					dispatchMusicMemberLeave(t, e.Client(), &session)
					return respond(kind, data, opts...)
				}
			}
			m := newMusicPlayback(t.Context(), &session, sources)
			m.newConn = func(*bot.Client, snowflake.ID) voice.Conn { return &testToneConn{ready: true} }
			t.Cleanup(m.close)
			handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
			select {
			case update := <-updates:
				if update.Content == nil || *update.Content != want {
					t.Fatalf("reply=%#v", update)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("no original response update")
			}
		})
	}
}

func TestMusicStopDuringExtractionThroughCommands(t *testing.T) {
	binary, dir := extractorFixture(t, "printf x > started\nsleep 30\n")
	sources := newMusicSources(t.Context(), binary)
	defer sources.close()
	updates := make(chan discord.MessageUpdate, 2)
	e := musicCommandFixture(t, updates)
	var session voiceTestSession
	m := newMusicPlayback(t.Context(), &session, sources)
	m.newConn = func(*bot.Client, snowflake.ID) voice.Conn { return &testToneConn{ready: true} }
	t.Cleanup(m.close)
	handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("extractor did not start")
		}
		time.Sleep(time.Millisecond)
	}
	stop := musicCommandFixture(t, updates)
	var data discord.SlashCommandInteractionData
	if err := json.Unmarshal([]byte(`{"type":1,"name":"stop"}`), &data); err != nil {
		t.Fatal(err)
	}
	handleMusic(t.Context(), stop, 42, data, m)
	want := map[string]bool{":stop_button: Stopped and disconnected.": true, ":x: The voice session ended. Try the command again.": true}
	for range 2 {
		select {
		case update := <-updates:
			if update.Content == nil || !want[*update.Content] {
				t.Fatalf("unexpected reply=%#v", update)
			}
			delete(want, *update.Content)
		case <-time.After(2 * time.Second):
			t.Fatal("stop or cancelled play did not complete")
		}
	}
	if channel, _ := session.current(); channel != 0 {
		t.Fatal("session retained after stop")
	}
}

func TestMusicNowPlayingMatchesPinnedPython(t *testing.T) {
	data, err := os.ReadFile("testdata/music-source.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Replies map[string]struct {
			Content         string
			Ephemeral       bool
			AllowedMentions discord.AllowedMentions `json:"allowed_mentions"`
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	title := "**song** _title_"
	track := &musicMetadata{Title: &title, Duration: json.RawMessage(`213`)}
	reply := fixture.Replies["now_playing"]
	if musicNowPlaying(track) != reply.Content || reply.Ephemeral || len(reply.AllowedMentions.Parse) != 0 {
		t.Fatalf("now-playing contract differs: %#v", reply)
	}
	if fixture.Replies["stop"].Content != ":stop_button: Stopped and disconnected." || fixture.Replies["stop"].Ephemeral {
		t.Fatal("stop contract differs")
	}
}

func dispatchMusicMemberLeave(t *testing.T, client *bot.Client, slot *voiceTestSession) {
	t.Helper()
	client.Caches.RemoveVoiceState(42, 7)
	channel := snowflake.ID(43)
	e := &events.GuildVoiceStateUpdate{GenericGuildVoiceState: &events.GenericGuildVoiceState{GenericEvent: events.NewGenericEvent(client, 0, 0), VoiceState: discord.VoiceState{GuildID: 42, UserID: 7}}, OldVoiceState: discord.VoiceState{GuildID: 42, UserID: 7, ChannelID: &channel}}
	handleMusicVoiceState(t.Context(), e, 42, slot)
}

// Stage admission follows Python. Discord still controls whether the bot
// has been promoted to speaker, which needs a real Stage test.
type stageTestChannel struct{ discord.GuildVoiceChannel }

func (stageTestChannel) Type() discord.ChannelType { return 13 }

func TestStagePlaybackAdmission(t *testing.T) {
	m, client, api, opens := musicControlFixture(t)
	var stage stageTestChannel
	if err := json.Unmarshal([]byte(`{"id":"43","guild_id":"42","type":13}`), &stage); err != nil {
		t.Fatal(err)
	}
	client.Caches.AddChannel(stage)
	e := musicCommandEvent(t, client, "play", "stage", func(kind discord.InteractionResponseType, _ discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if kind != discord.InteractionResponseTypeDeferredCreateMessage {
			t.Error("expected public defer")
		}
		return nil
	})
	handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
	if opens.Load() != 1 {
		t.Fatal("expected one Stage connection")
	}
}
