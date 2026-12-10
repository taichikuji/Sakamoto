//go:build voicesmoke

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
		{"queue pending", "play", "https://example.com/a.mp3", "Queuing is still pending", true, 43},
		{"search pending", "play", "some song", "direct HTTP(S)", true, 0},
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
			input := fmt.Sprintf(`{"guild_id":"42","member":{"user":{"id":"7"},"permissions":"0"},"data":{"type":1,"name":%q,"options":[{"type":3,"name":"query","value":%q}]}}`, tt.command, tt.query)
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
			handleMusic(context.Background(), e, 42, e.SlashCommandInteractionData(), &session)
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
