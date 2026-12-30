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
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func TestLoaderRegistrationMatchesPython(t *testing.T) {
	input, err := os.ReadFile("testdata/loader.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ Commands any }
	if err = json.Unmarshal(input, &fixture); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(loaderCommands())
	if err != nil {
		t.Fatal(err)
	}
	var got any
	if err = json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(fixture.Commands)) {
		t.Fatalf("registration differs: %s", encoded)
	}
}

func TestLoaderRepliesMatchPython(t *testing.T) {
	input, err := os.ReadFile("testdata/loader.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Replies []struct {
			Action, Extension, Error, Text string
			Private                        bool
		}
	}
	if err = json.Unmarshal(input, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tt := range fixture.Replies {
		t.Run(tt.Action+"/"+tt.Error, func(t *testing.T) {
			l := &loader{ctx: t.Context()}
			defer l.close()
			name := tt.Extension
			switch tt.Error {
			case "RuntimeError":
				t.Skip("Python import machinery only")
			case "ExtensionNotFound", "NoEntryPointError":
				if tt.Action == "reload" {
					t.Skip("compiled extension cannot disappear during reload")
				}
				if tt.Error == "NoEntryPointError" {
					name = "audio._audio_engine"
				}
			default:
				failing := false
				l.add(name, nil, func(context.Context, *extension) error {
					if failing {
						return errors.New("unavailable")
					}
					return nil
				})
				if tt.Action == "load" && tt.Error != "ExtensionAlreadyLoaded" || tt.Error == "ExtensionNotLoaded" {
					l.change("unload", name)
				}
				failing = tt.Error == "ExtensionFailed"
			}
			got := l.authorizedChange(tt.Error != "CheckFailure", tt.Action, name)
			if !tt.Private || got != strings.ReplaceAll(tt.Text, tt.Extension, name) {
				t.Fatalf("got %q, want %q", got, tt.Text)
			}
		})
	}
}

func TestLoaderLifecycleAndRollback(t *testing.T) {
	l := &loader{ctx: t.Context()}
	defer l.close()
	var calls, closed int
	failed := false
	l.add("general.help", []discord.SlashCommandCreate{{Name: "help"}}, func(ctx context.Context, x *extension) error {
		if failed {
			return errors.New("setup error")
		}
		x.listeners = []listener{listen(func(value int) { calls += value })}
		x.close = func() {
			if ctx.Err() == nil {
				t.Error("resources closed before cancellation")
			}
			closed++
		}
		return nil
	})
	original := l.modules[0].active.Load()
	l.dispatch(1)
	failed = true
	l.change("reload", "general.help")
	if original != l.modules[0].active.Load() || closed != 0 {
		t.Fatal("failed reload removed live module")
	}
	failed = false
	l.change("reload", "general.help")
	if original == l.modules[0].active.Load() || closed != 1 {
		t.Fatal("reload did not replace handlers")
	}
	l.dispatch(2)
	l.change("unload", "general.help")
	l.dispatch(4)
	if len(l.commands()) != 0 || calls != 3 || closed != 2 {
		t.Fatal("unloaded module still active")
	}
	l.change("load", "general.help")
	l.dispatch(8)
	if len(l.commands()) != 1 || calls != 11 {
		t.Fatal("module did not resume")
	}
}

func TestLoaderConcurrentDispatch(t *testing.T) {
	l := &loader{ctx: t.Context()}
	var opened, closed atomic.Int32
	l.add("community.redirect", nil, func(ctx context.Context, x *extension) error {
		opened.Add(1)
		x.close = func() { closed.Add(1) }
		x.listeners = []listener{listen(func(int) { _ = ctx.Err() })}
		return nil
	})
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() { l.dispatch(1); _ = l.commands() })
		wg.Go(func() { l.change("reload", "community.redirect") })
	}
	wg.Wait()
	l.close()
	if opened.Load() != 65 || opened.Load() != closed.Load() {
		t.Fatal("leaked extension")
	}
}

func TestLoaderSerializesPersistentReload(t *testing.T) {
	l := &loader{ctx: t.Context()}
	defer l.close()
	var previous *sync.Mutex
	var lifetime context.Context
	fail := false
	l.add("moderation.votekick", nil, func(ctx context.Context, x *extension) error {
		if previous != nil && previous.TryLock() {
			previous.Unlock()
			t.Error("replacement read SQLite while previous workers could still commit")
		}
		if fail {
			return errors.New("setup error")
		}
		previous = &sync.Mutex{}
		x.stateMu = previous
		lifetime = ctx
		return nil
	})
	old, mu := lifetime, previous
	fail = true
	l.change("reload", "moderation.votekick")
	if old.Err() != nil || !mu.TryLock() {
		t.Fatal("failed reload cancelled or locked the active module")
	}
	mu.Unlock()
	fail = false
	l.change("reload", "moderation.votekick")
	if old.Err() == nil || !mu.TryLock() || lifetime.Err() != nil {
		t.Fatal("successful reload left invalid worker state")
	}
	mu.Unlock()
}

func TestLoaderOwnerOnlyInteraction(t *testing.T) {
	replies := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /applications/@me":
			fmt.Fprint(w, `{"id":"99","owner":{"id":"7"}}`)
		case "PATCH /webhooks/99/fixture/messages/@original":
			var message discord.MessageUpdate
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil || message.Content == nil {
				t.Error("empty response")
				return
			}
			replies <- *message.Content
			fmt.Fprint(w, `{"id":"50","channel_id":"12"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := &bot.Client{ApplicationID: 99, Rest: rest.New(rest.NewClient("fixture", rest.WithURL(server.URL), rest.WithHTTPClient(server.Client())))}
	l := &loader{ctx: t.Context()}
	defer l.close()
	var starts int
	l.add("general.info", nil, func(context.Context, *extension) error { starts++; return nil })
	handler := l.handler(func() snowflake.ID { return 42 }, &applicationOwners{})
	for _, tc := range []struct {
		guild, user, wantStarts int
		want                    string
	}{
		{43, 7, 1, ""},
		{42, 8, 1, ":x: Only the bot owner can run this command."},
		{42, 7, 2, ":white_check_mark: Reloaded extension 'general.info' successfully."},
	} {
		acknowledged := false
		e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(c, 0, 0), Respond: func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			m, ok := data.(discord.MessageCreate)
			if kind != discord.InteractionResponseTypeDeferredCreateMessage || !ok || m.Flags != discord.MessageFlagEphemeral {
				t.Errorf("expected private defer, got %v %#v", kind, data)
			}
			acknowledged = true
			return nil
		}}
		raw := fmt.Sprintf(`{"id":"77","application_id":"99","token":"fixture","guild_id":"%d","channel":{"id":"12","type":0},"member":{"user":{"id":"%d"},"permissions":"0"},"data":{"type":1,"name":"reload","options":[{"type":3,"name":"extension","value":"general.info"}]}}`, tc.guild, tc.user)
		if err := json.Unmarshal([]byte(raw), &e.ApplicationCommandInteraction); err != nil {
			t.Fatal(err)
		}
		handler(e)
		l.workers.Wait()
		if starts != tc.wantStarts || acknowledged != (tc.want != "") {
			t.Fatalf("starts=%d acknowledged=%t", starts, acknowledged)
		}
		if tc.want != "" {
			select {
			case reply := <-replies:
				if reply != tc.want {
					t.Error(reply)
				}
			default:
				t.Error("missing reply")
			}
		}
	}
}

func TestLoaderReloadKeepsCommandsDuringCleanup(t *testing.T) {
	l := &loader{ctx: t.Context()}
	defer l.close()
	l.add("moderation.votekick", []discord.SlashCommandCreate{{Name: "votekick"}}, func(ctx context.Context, x *extension) error {
		x.close = func() {
			if !l.closed && len(l.commands()) != 1 {
				t.Error("sync could remove an active command during reload")
			}
		}
		return nil
	})
	l.change("reload", "moderation.votekick")
}
