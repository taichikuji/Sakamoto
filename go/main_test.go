package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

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
		{"another command", `"42"`, "info", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			event := &events.ApplicationCommandInteractionCreate{}
			input := fmt.Sprintf(`{"guild_id":%s,"data":{"type":1,"name":%q}}`, tt.guild, tt.command)
			if err := json.Unmarshal([]byte(input), &event.ApplicationCommandInteraction); err != nil {
				t.Fatal(err)
			}
			replied := false
			event.Respond = func(kind discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
				replied = true
				msg, ok := data.(discord.MessageCreate)
				if !ok || kind != discord.InteractionResponseTypeCreateMessage || msg.Flags != discord.MessageFlagEphemeral || msg.Content != "Sakamoto-Go is online." {
					t.Fatalf("unexpected response: %v, %#v", kind, data)
				}
				return nil
			}
			if err := reply(event, 42); err != nil {
				t.Fatal(err)
			}
			if replied != tt.want {
				t.Fatalf("replied = %v, want %v", replied, tt.want)
			}
		})
	}
}

func TestReadDevToken(t *testing.T) {
	got, err := readDevToken(strings.NewReader("fake-dev-token\nignored"))
	if err != nil || got != "fake-dev-token\n" {
		t.Fatalf("read token line: %v", err)
	}
	if _, err := readDevToken(strings.NewReader(strings.Repeat("x", 1024))); err == nil {
		t.Fatal("accepted oversized token input")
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
