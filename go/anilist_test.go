package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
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

func TestAniListEmbedsMatchPinnedPython(t *testing.T) {
	file, err := os.Open("testdata/anilist.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var cases struct {
		Embeds []struct {
			Kind   string
			Data   aniResult
			Cached bool
			Embed  discord.Embed
		}
		Descriptions []struct{ Input, Want string }
	}
	decoder := json.NewDecoder(file)
	decoder.UseNumber()
	if err = decoder.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	for i, tt := range cases.Embeds {
		if got := aniEmbed(tt.Data, tt.Kind, tt.Cached); !reflect.DeepEqual(got, tt.Embed) {
			t.Errorf("case %d: got %#v want %#v", i, got, tt.Embed)
		}
	}
	for i, tt := range cases.Descriptions {
		if got := cleanAniDescription(tt.Input, "No synopsis available."); got != tt.Want {
			t.Errorf("description %d: %q want %q", i, got, tt.Want)
		}
	}
}

func TestAniListThroughCommandEntryPoint(t *testing.T) {
	for _, count := range []int{-1, 0, 1, 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if count < 0 {
					w.WriteHeader(429)
					return
				}
				media := []any{}
				for i := range count {
					media = append(media, map[string]any{"title": map[string]string{"romaji": fmt.Sprintf("Naruto %d", i+1)}})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"Page": map[string]any{"media": media}}})
			}))
			defer provider.Close()
			var mu sync.Mutex
			var methods []string
			var messages []discord.MessageCreate
			var updates []discord.MessageUpdate
			discordAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				methods = append(methods, r.Method)
				if r.Method == http.MethodPatch {
					if !strings.HasSuffix(r.URL.Path, "/messages/@original") {
						t.Error("result no longer edits the original slash interaction")
					}
					var update discord.MessageUpdate
					if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
						t.Error(err)
					}
					updates = append(updates, update)
				}
				if r.Method == http.MethodPost {
					var message discord.MessageCreate
					if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
						t.Error(err)
					}
					messages = append(messages, message)
				}
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodDelete {
					w.WriteHeader(204)
					return
				}
				fmt.Fprint(w, `{"id":"123","channel_id":"42","content":"","type":0,"author":{"id":"99","username":"Yui"}}`)
			}))
			defer discordAPI.Close()
			api := rest.New(rest.NewClient("unused", rest.WithURL(discordAPI.URL), rest.WithHTTPClient(discordAPI.Client())))
			e := &events.ApplicationCommandInteractionCreate{GenericEvent: events.NewGenericEvent(&bot.Client{Rest: api}, 0, 0)}
			if err := json.Unmarshal([]byte(`{"id":"77","application_id":"99","token":"test-only","guild_id":"42","member":{"user":{"id":"7"}},"data":{"type":1,"name":"anilist","options":[{"type":1,"name":"anime","options":[{"type":3,"name":"query","value":"Naruto"}]}]}}`), &e.ApplicationCommandInteraction); err != nil {
				t.Fatal(err)
			}
			e.Respond = func(kind discord.InteractionResponseType, value discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				if kind != discord.InteractionResponseTypeDeferredCreateMessage || value != nil {
					t.Error("defer must match Python's public loading state")
				}
				return nil
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pager := newMessagePager(ctx, func() snowflake.ID { return 42 })
			runAniList(ctx, e, e.Data.(discord.SlashCommandInteractionData), newAniList(provider.Client(), provider.URL), pager)
			mu.Lock()
			defer mu.Unlock()
			if count <= 0 {
				if strings.Join(methods, ",") != "PATCH,POST,DELETE" || len(messages) != 1 || messages[0].Flags != discord.MessageFlagEphemeral {
					t.Fatal("failure did not resolve loading, send privately and clean up", methods)
				}
				want := ":x: AniList API is rate limiting requests. Please try again later."
				if count == 0 {
					want = ":mag: No anime found for `Naruto`."
				}
				if messages[0].Content != want || updates[0].Content == nil || *updates[0].Content != "\u200b" {
					t.Fatal("failure text or defer resolution changed")
				}
				return
			}
			if strings.Join(methods, ",") != "PATCH" || len(messages) != 0 || len(updates) != 1 {
				t.Fatal("successful result created/deleted a message instead of retaining the interaction", methods)
			}
			update := updates[0]
			if update.Embeds == nil || (*update.Embeds)[0].Title != "Naruto 1" || (count == 1 && update.Components != nil) || (count > 1 && (update.Components == nil || len(*update.Components) != 1)) {
				t.Fatal("result lost its embed or controls")
			}
		})
	}
}

func TestAniListCommandMatchesPinnedPython(t *testing.T) {
	input, err := os.ReadFile("testdata/anilist-command.json")
	if err != nil {
		t.Fatal(err)
	}
	// These APIs omit false/null defaults differently. Preserve every nondefault
	// field, option, choice, bound, description and ordering in this comparison.
	var want, got any
	if err = json.Unmarshal(input, &want); err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(anilistCommand())
	_ = json.Unmarshal(gotJSON, &got)
	if !reflect.DeepEqual(normalizeCommandPayload(got), normalizeCommandPayload(want)) {
		t.Fatalf("command payload mismatch\ngot %s\nwant %s", gotJSON, input)
	}
}

func normalizeCommandPayload(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for k, item := range v {
			// discord.py emits integer permission bits; DisGo uses the API's
			// decimal string representation of exactly the same bit set.
			if k == "default_member_permissions" && item != nil {
				item = fmt.Sprint(item)
				v[k] = item
			}
			emptyOptions := false
			if options, ok := item.([]any); ok && k == "options" && len(options) == 0 {
				emptyOptions = true
			}
			// SDK omits Discord's legacy default dm_permission=true; the
			// handler independently excludes DMs like Python's guild-only tree.
			if item == nil || item == false || emptyOptions || k == "dm_permission" && item == true {
				delete(v, k)
			} else {
				v[k] = normalizeCommandPayload(item)
			}
		}
	case []any:
		for i := range v {
			v[i] = normalizeCommandPayload(v[i])
		}
	}
	return value
}

func TestAniListCacheCoalescesAndAutocompleteSeedsExactResult(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"data":{"Page":{"media":[{"title":{"romaji":"Naruto"}},{"title":{"romaji":"Naruto Shippuden"}}]}}}`)
	}))
	defer server.Close()
	c := newAniList(server.Client(), server.URL)
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_, _, err := c.search(t.Context(), "nar", "ANIME")
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("requests=%d", calls.Load())
	}
	choices, err := c.autocomplete(t.Context(), "NARU", "ANIME")
	if err != nil || len(choices) != 2 || calls.Load() != 1 {
		t.Fatalf("choices=%v err=%v requests=%d", choices, err, calls.Load())
	}
	results, cached, err := c.search(t.Context(), choices[1].name, "ANIME")
	if err != nil || !cached || len(results) != 1 || aniNames(results[0], "ANIME")[0] != "Naruto Shippuden" || calls.Load() != 1 {
		t.Fatal("selected suggestion did not use exact cache")
	}
	entry, _ := c.cached("ANIME:naruto shippuden")
	if !entry.expires.Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatal("prefix seeding extended expiry")
	}
	now = now.Add(8 * 24 * time.Hour)
	_, cached, err = c.search(t.Context(), "nar", "ANIME")
	if err != nil || cached || calls.Load() != 2 {
		t.Fatal("expired entry reused")
	}
	if aniNormalize("  STRAẞE   Anime ") != "strasse anime" {
		t.Fatal("Unicode casefold differs")
	}
	c.mu.Lock()
	for i := 0; i < 270; i++ {
		c.put(fmt.Sprint(i), nil, now.Add(time.Hour))
	}
	size := len(c.cache)
	c.mu.Unlock()
	if size != 256 {
		t.Fatalf("cache size=%d", size)
	}
}

func TestAniListFailuresAndTopFilters(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		status     int
	}{{"rate limited", "", 429}, {"provider error", `{"errors":[{"message":"oops"}]}`, 200}, {"wrong shape", `{"data":{"Page":{"media":[null]}}}`, 200}, {"trailing", `{"data":{"Page":{"media":[]}}}junk`, 200}, {"oversize", strings.Repeat(" ", 2<<20) + `{}`, 200}} {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			c := newAniList(server.Client(), server.URL)
			for range 2 {
				if _, _, err := c.search(t.Context(), "test", "ANIME"); err == nil {
					t.Fatal("invalid response accepted")
				}
			}
			if calls != 2 {
				t.Fatal("failure cached")
			}
		})
	}
	var variables map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Variables map[string]any }
		_ = json.NewDecoder(r.Body).Decode(&request)
		variables = request.Variables
		fmt.Fprint(w, `{"data":{"Page":{"media":[]}}}`)
	}))
	defer server.Close()
	c := newAniList(server.Client(), server.URL)
	c.now = func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }
	_, _, err := c.top(t.Context(), "MANGA", 0, "  Slice   of Life ", "WINTER", "NOVEL")
	if err != nil {
		t.Fatal(err)
	}
	if variables["yearStart"] != float64(20260000) || variables["yearEnd"] != float64(20270000) || variables["genre"] != "Slice of Life" || variables["type"] != "MANGA" || variables["perPage"] != float64(10) {
		t.Fatalf("variables=%v", variables)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.gate <- struct{}{}
	if _, _, err = c.search(ctx, "new", "ANIME"); err == nil {
		t.Fatal("cancelled miss continued")
	}
	<-c.gate
}

func TestAniListLiveProvider(t *testing.T) {
	if os.Getenv("SAKAMOTO_ANILIST_LIVE") != "1" {
		t.Skip("explicit public-provider check; no Discord credentials required")
	}
	c := newAniList(integrationHTTP, "https://graphql.anilist.co")
	for _, tt := range []struct{ kind, query string }{{"ANIME", "Naruto"}, {"MANGA", "Berserk"}, {"CHARACTER", "Lelouch"}, {"USER", "AniList"}} {
		results, _, err := c.search(t.Context(), tt.query, tt.kind)
		if err != nil {
			t.Fatalf("%s provider: %v", tt.kind, err)
		}
		if len(results) == 0 {
			t.Fatalf("%s has no live results", tt.kind)
		}
		if embed := aniEmbed(results[0], tt.kind, false); embed.Title == "" || embed.URL == "" {
			t.Fatalf("%s missing live title/link", tt.kind)
		}
		t.Logf("%s: %d real results", tt.kind, len(results))
	}
	results, _, err := c.top(t.Context(), "ANIME", 0, "", "", "")
	if err != nil || len(results) == 0 {
		t.Fatalf("top provider: results=%d err=%v", len(results), err)
	}
}

func TestAniListWeeklyAndEmptyInputStayPrivate(t *testing.T) {
	for _, sub := range []string{"weekly", "anime", "character"} {
		e := &events.ApplicationCommandInteractionCreate{}
		input := fmt.Sprintf(`{"guild_id":"42","member":{"user":{"id":"7"}},"data":{"type":1,"name":"anilist","options":[{"type":1,"name":%q,"options":[]}]}}`, sub)
		if err := json.Unmarshal([]byte(input), &e.ApplicationCommandInteraction); err != nil {
			t.Fatal(err)
		}
		var message discord.MessageCreate
		e.Respond = func(_ discord.InteractionResponseType, value discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			message = value.(discord.MessageCreate)
			return nil
		}
		runAniList(t.Context(), e, e.Data.(discord.SlashCommandInteractionData), nil, nil)
		if message.Flags != discord.MessageFlagEphemeral {
			t.Fatal("reply not private")
		}
		if sub == "weekly" && message.Content != aniWeekly {
			t.Fatal("weekly changed")
		}
		if sub == "anime" && message.Content != ":x: Enter a anime title to search for." {
			t.Fatal(message.Content)
		}
	}
	pages := aniPages([]aniResult{{}, {}}, "ANIME", false, false)
	if pages[1].Footer.Text != "Page 2/2 • —" {
		t.Fatal("pagination footer")
	}
	view := &pageView{owner: 7, pages: pages, denied: aniOwnerError, arrows: true}
	row := view.components("pages:1")[0].(discord.ActionRowComponent)
	if row.Components[0].(discord.ButtonComponent).Emoji.Name != "⬅️" {
		t.Fatal("arrow missing")
	}
	_ = view.turn(helpClick(8, func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		if data.(discord.MessageCreate).Content != aniOwnerError {
			t.Fatal("ownership reply changed")
		}
		return nil
	}), "pages:1", 1)
}

func TestSharedPagerExpiresAndReleasesViews(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := newMessagePager(ctx, func() snowflake.ID { return 42 })
	e := &events.ApplicationCommandInteractionCreate{}
	if err := json.Unmarshal([]byte(`{"id":"55","guild_id":"42","member":{"user":{"id":"7"}},"data":{"type":1,"name":"anilist"}}`), &e.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	expired := make(chan discord.MessageUpdate, 1)
	err := p.show(ctx, e, aniPages([]aniResult{{}, {}}, "ANIME", false, false), time.Millisecond, aniOwnerError, func(discord.MessageCreate) error { return nil }, func(update discord.MessageUpdate) error { expired <- update; return nil })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case update := <-expired:
		for _, c := range (*update.Components)[0].(discord.ActionRowComponent).Components {
			if !c.(discord.ButtonComponent).Disabled {
				t.Fatal("expired button still active")
			}
		}
	case <-time.After(time.Second):
		t.Fatal("expiry did not release controls")
	}
	p.mu.Lock()
	size := len(p.views)
	p.mu.Unlock()
	if size != 0 {
		t.Fatal("expired view retained")
	}
	ctx2, stop := context.WithCancel(t.Context())
	p2 := newMessagePager(ctx2, func() snowflake.ID { return 42 })
	if err = p2.show(ctx2, e, aniPages([]aniResult{{}, {}}, "ANIME", false, false), time.Hour, aniOwnerError, func(discord.MessageCreate) error { return nil }, nil); err != nil {
		t.Fatal(err)
	}
	stop()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		p2.mu.Lock()
		closed, size := p2.closed, len(p2.views)
		p2.mu.Unlock()
		if closed && size == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("shutdown retained views/timers")
}
