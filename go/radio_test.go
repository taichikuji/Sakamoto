//go:build voicesmoke

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func radioInteraction(t *testing.T, client *bot.Client, sub, query string, respond func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error) *events.ApplicationCommandInteractionCreate {
	t.Helper()
	e := musicCommandEvent(t, client, "radio", "radio", respond)
	options := "[]"
	if sub == "search" {
		options = fmt.Sprintf(`[{"type":3,"name":"query","value":%q}]`, query)
	}
	var data discord.SlashCommandInteractionData
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"name":"radio","type":1,"options":[{"type":1,"name":%q,"options":%s}]}`, sub, options)), &data); err != nil {
		t.Fatal(err)
	}
	e.Data = data
	return e
}
func radioProviderFixture(t *testing.T, m *musicPlayback, api *musicTestAPI, mode string) *atomic.Int32 {
	t.Helper()
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if mode == "blocked" {
			<-r.Context().Done()
			return
		}
		if mode == "provider_error" {
			w.WriteHeader(503)
			return
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/ara/content/channel/"):
			if mode == "station_error" {
				w.WriteHeader(404)
			} else {
				fmt.Fprint(w, `{"data":{"title":"**Radio** _One_"}}`)
			}
		case r.URL.Path == "/search":
			if mode == "station_error" {
				fmt.Fprint(w, `{"hits":{"hits":[]}}`)
			} else {
				fmt.Fprint(w, `{"hits":{"hits":[{"_source":{"page":{"type":"channel","title":"**Radio** _One_","url":"/listen/station/station"}}}]}}`)
			}
		case r.URL.Path == "/ara/content/places":
			fmt.Fprint(w, `{"data":{"list":[{"id":"place"}]}}`)
		case r.URL.Path == "/ara/content/page/place/channels":
			fmt.Fprint(w, `{"data":{"content":[{"items":[{"page":{"type":"channel","title":"**Radio** _One_","href":"/listen/station/station"}}]}]}}`)
		case strings.HasPrefix(r.URL.Path, "/ara/content/listen/"):
			w.Header().Set("Location", api.sourceURL)
			w.WriteHeader(302)
		default:
			t.Errorf("unexpected Garden endpoint %s", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	m.garden = &gardenClient{http: server.Client(), api: server.URL}
	return calls
}

func TestAudioRequestRechecksBotChannelAfterAcknowledgement(t *testing.T) {
	for _, command := range []string{"play", "radio"} {
		t.Run(command, func(t *testing.T) {
			m, client, api, opens := musicControlFixture(t)
			client.Caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: 9}})
			ack := func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
				return nil
			}
			first := musicCommandEvent(t, client, "play", "first", ack)
			handleMusic(t.Context(), first, 42, first.SlashCommandInteractionData(), m)
			expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
			channel := snowflake.ID(45)
			client.Caches.AddVoiceState(discord.VoiceState{GuildID: 42, UserID: 8, ChannelID: &channel})
			move := func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				if kind != discord.InteractionResponseTypeDeferredCreateMessage || data != nil {
					t.Error("public defer changed")
				}
				dispatchMusicBotMove(t, client, m.slot, 43, 45)
				return nil
			}
			if command == "radio" {
				radioProviderFixture(t, m, api, "start")
				e := radioInteraction(t, client, "search", "station", move)
				handleRadio(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
			} else {
				e := musicCommandEvent(t, client, "play", "second", move)
				handleMusic(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
			}
			expectMusicReply(t, api, ":x: I am already playing in another voice channel.")
			current, queued, _ := m.currentRun().snapshot()
			if current == nil || len(queued) != 0 || opens.Load() != 1 {
				t.Fatal("old-channel request changed moved playback")
			}
		})
	}
}
func TestRadioCommandMatchesPinnedPython(t *testing.T) {
	data, err := os.ReadFile("testdata/radio.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ Command any }
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(radioCommand())
	var got any
	_ = json.Unmarshal(encoded, &got)
	if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(fixture.Command)) {
		t.Fatalf("radio registration differs: %s", encoded)
	}
}
func TestRadioRepliesThroughSharedPlaybackMatchPinnedPython(t *testing.T) {
	data, err := os.ReadFile("testdata/radio.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Replies map[string]struct{ Text string }
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"start", "balloon", "queued", "station_error", "provider_error", "changed_channel"} {
		t.Run(mode, func(t *testing.T) {
			m, client, api, opens := musicControlFixture(t)
			radioProviderFixture(t, m, api, mode)
			ack := func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				if kind != discord.InteractionResponseTypeDeferredCreateMessage || data != nil {
					t.Error("radio public defer changed")
				}
				if mode == "changed_channel" {
					dispatchMusicMemberLeave(t, client, m.slot)
				}
				return nil
			}
			if mode == "queued" {
				first := musicCommandEvent(t, client, "play", "first", ack)
				handleMusic(t.Context(), first, 42, first.SlashCommandInteractionData(), m)
				expectMusicReply(t, api, ":notes: Now playing: **Track** [1:00]")
			}
			sub := "search"
			if mode == "balloon" {
				sub = "balloon"
			}
			e := radioInteraction(t, client, sub, "station", ack)
			handleRadio(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
			reply := fixture.Replies[mode].Text
			if mode == "balloon" {
				reply = fixture.Replies["start"].Text
			}
			expectMusicReply(t, api, reply)
			if mode == "start" || mode == "balloon" || mode == "queued" {
				if opens.Load() != 1 {
					t.Fatal("radio did not share one voice connection")
				}
				if mode == "queued" {
					skip := musicCommandEvent(t, client, "skip", "skip", func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
						return nil
					})
					handleMusic(t.Context(), skip, 42, skip.SlashCommandInteractionData(), m)
					expectMusicReply(t, api, ":radio: Playing **\\*\\*Radio\\*\\* \\_One\\_** on Radio Garden")
					if opens.Load() != 1 {
						t.Fatal("radio transition created a second connection")
					}
				} else {
					m.sources.mu.Lock()
					cached := len(m.sources.cache)
					m.sources.mu.Unlock()
					if cached != 0 {
						t.Fatal("radio invoked the music extractor")
					}
				}
			} else {
				deadline := time.Now().Add(time.Second)
				for m.currentRun() != nil && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if opens.Load() != 0 || m.currentRun() != nil {
					t.Fatal("failed/changed radio lookup joined or leaked voice")
				}
			}
		})
	}
}
func TestRadioPreflightIsPrivateAndSkipsProvider(t *testing.T) {
	for _, empty := range []bool{false, true} {
		m, client, api, opens := musicControlFixture(t)
		calls := radioProviderFixture(t, m, api, "start")
		client.Caches.RemoveVoiceState(42, 7)
		query := "station"
		want := ":x: You need to be in a voice channel to use this command."
		if empty {
			query = " "
			want = ":x: You must provide a station query, URL, or channel ID."
		}
		called := false
		e := radioInteraction(t, client, "search", query, func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			message := data.(discord.MessageCreate)
			if kind != discord.InteractionResponseTypeCreateMessage || message.Flags != discord.MessageFlagEphemeral || message.Content != want {
				t.Error("radio preflight response differs")
			}
			called = true
			return nil
		})
		handleRadio(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
		if !called || calls.Load() != 0 || opens.Load() != 0 {
			t.Fatal("preflight started provider or voice work")
		}
	}
}
func TestStopDuringRadioLookupCancelsWithoutLateJoin(t *testing.T) {
	m, client, api, opens := musicControlFixture(t)
	calls := radioProviderFixture(t, m, api, "blocked")
	ack := func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return nil
	}
	e := radioInteraction(t, client, "search", "station", ack)
	handleRadio(t.Context(), e, 42, e.SlashCommandInteractionData(), m)
	deadline := time.Now().Add(time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls.Load() == 0 {
		t.Fatal("radio provider was never called")
	}
	stop := musicCommandEvent(t, client, "stop", "stop", ack)
	handleMusic(t.Context(), stop, 42, stop.SlashCommandInteractionData(), m)
	expectMusicReply(t, api, ":x: The voice session ended. Try the command again.")
	expectMusicReply(t, api, ":stop_button: Stopped and disconnected.")
	if opens.Load() != 0 || m.currentRun() != nil {
		t.Fatal("cancelled radio lookup joined late")
	}
}
func TestRadioAutocompleteThroughOwnedWorker(t *testing.T) {
	m, _, api, _ := musicControlFixture(t)
	radioProviderFixture(t, m, api, "start")
	e := &events.AutocompleteInteractionCreate{}
	if err := json.Unmarshal([]byte(`{"data":{"type":1,"name":"radio","options":[{"type":1,"name":"search","options":[{"type":3,"name":"query","value":"radio","focused":true}]}]}}`), &e.AutocompleteInteraction); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 1)
	e.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		encoded, _ := json.Marshal(data)
		var response struct {
			Choices []discord.AutocompleteChoiceString
		}
		_ = json.Unmarshal(encoded, &response)
		if kind != discord.InteractionResponseTypeAutocompleteResult || len(response.Choices) != 1 || response.Choices[0].Value != "station" {
			t.Errorf("radio autocomplete differs: %s", encoded)
		}
		done <- struct{}{}
		return nil
	}
	m.radioAutocomplete(e)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("autocomplete never replied")
	}
}
