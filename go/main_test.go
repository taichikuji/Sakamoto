package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func TestRunRejectsInvalidTestConfig(t *testing.T) {
	for _, tt := range []struct{ token, guild, want string }{
		{"", "42", "SAKAMOTO_GO_TOKEN"},
		{"fake", "not-a-server", "SAKAMOTO_GO_GUILD_ID"},
		{"fake", "0", "SAKAMOTO_GO_GUILD_ID"},
	} {
		if err := run(context.Background(), tt.token, tt.guild); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("run error = %v, want %s", err, tt.want)
		}
	}
}

func TestReplyOnlyInConfiguredGuild(t *testing.T) {
	for _, tt := range []struct {
		name, guild, command string
		want                 bool
	}{
		{"test guild", `"42"`, commandName, true},
		{"another guild", `"99"`, commandName, false},
		{"direct message", "null", commandName, false},
		{"info in test guild", `"42"`, "info", true},
		{"info in another guild", `"99"`, "info", false},
		{"info in direct message", "null", "info", false},
		{"another command", `"42"`, "unrelated", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			caches := cache.New(cache.WithCaches(cache.FlagGuilds))
			for _, id := range []snowflake.ID{42, 99} {
				caches.AddGuild(discord.CacheGuild{ID: id})
			}
			event := &events.ApplicationCommandInteractionCreate{
				GenericEvent: events.NewGenericEvent(&bot.Client{Caches: caches}, 0, 0),
			}
			input := fmt.Sprintf(`{"guild_id":%s,"data":{"type":1,"name":%q}}`, tt.guild, tt.command)
			if err := json.Unmarshal([]byte(input), &event.ApplicationCommandInteraction); err != nil {
				t.Fatal(err)
			}
			replied := false
			event.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				replied = true
				msg, ok := data.(discord.MessageCreate)
				if !ok || kind != discord.InteractionResponseTypeCreateMessage {
					t.Fatalf("unexpected response: %v, %#v", kind, data)
				}
				if tt.command == "info" {
					if msg.Flags != 0 || len(msg.Embeds) != 1 || msg.Embeds[0].Title != "Sakamoto-Go" {
						t.Fatalf("unexpected info response: %#v", msg)
					}
					fields := msg.Embeds[0].Fields
					if len(fields) != 5 || fields[0].Value != "1h 5m" || fields[1].Value != "2" || !strings.HasPrefix(fields[2].Value, "Go ") {
						t.Fatalf("unexpected info fields: %#v", fields)
					}
				} else if msg.Flags != discord.MessageFlagEphemeral || msg.Content != "Sakamoto-Go is online." {
					t.Fatalf("unexpected smoke response: %#v", msg)
				}
				return nil
			}
			if err := reply(event, 42, time.Now().Add(-65*time.Minute)); err != nil {
				t.Fatal(err)
			}
			if replied != tt.want {
				t.Fatalf("replied = %v, want %v", replied, tt.want)
			}
		})
	}
}

func TestSelectTestGuild(t *testing.T) {
	for _, tt := range []struct {
		name       string
		configured snowflake.ID
		guilds     []discord.UnavailableGuild
		want       snowflake.ID
	}{
		{name: "not installed"},
		{name: "detect test server", guilds: []discord.UnavailableGuild{{ID: 42, Unavailable: true}}, want: 42},
		{name: "refuse ambiguous selection", guilds: []discord.UnavailableGuild{{ID: 42}, {ID: 99}}},
		{name: "explicit selection", configured: 99, guilds: []discord.UnavailableGuild{{ID: 42}, {ID: 99}}, want: 99},
		{name: "configured server missing", configured: 42, guilds: []discord.UnavailableGuild{{ID: 99}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectTestGuild(tt.configured, tt.guilds)
			if got != tt.want || (err == nil) != (tt.want != 0) {
				t.Fatalf("server = %v, error = %v, want %v", got, err, tt.want)
			}
		})
	}
}

func TestReplyReportsDiscordFailure(t *testing.T) {
	event := &events.ApplicationCommandInteractionCreate{}
	if err := json.Unmarshal([]byte(`{"guild_id":"42","data":{"type":1,"name":"sakamoto-go"}}`), &event.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	want := errors.New("Discord response failed")
	event.Respond = func(discord.InteractionResponseType, discord.InteractionResponseData, ...rest.RequestOpt) error {
		return want
	}
	if err := reply(event, 42, time.Now()); !errors.Is(err, want) {
		t.Fatalf("reply error = %v, want %v", err, want)
	}
}
