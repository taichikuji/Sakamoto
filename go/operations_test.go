package main

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type simulatedApplication struct {
	calls int
	fail  bool
	app   discord.Application
}

func (s *simulatedApplication) GetCurrentApplication(...rest.RequestOpt) (*discord.Application, error) {
	s.calls++
	if s.fail {
		return nil, errors.New("offline")
	}
	return &s.app, nil
}

func TestApplicationOwnerParityAndCoalescing(t *testing.T) {
	app := discord.Application{Owner: &discord.User{ID: 99}, Team: &discord.Team{Members: []discord.TeamMember{
		{User: discord.User{ID: 1}, Role: discord.TeamRoleAdmin}, {User: discord.User{ID: 2}, Role: discord.TeamRoleDeveloper}, {User: discord.User{ID: 3}, Role: discord.TeamRoleReadOnly},
	}}}
	ids := ownerIDs(&app)
	if !ids[1] || !ids[2] || ids[3] || ids[99] {
		t.Fatalf("team owners: %v", ids)
	}
	api := &simulatedApplication{app: app}
	var owners applicationOwners
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if allowed, err := owners.allowed(context.Background(), api, 1); !allowed || err != nil {
				t.Errorf("owner denied: %v", err)
			}
		}()
	}
	wg.Wait()
	if api.calls != 1 {
		t.Fatalf("application requests=%d", api.calls)
	}
	api = &simulatedApplication{fail: true}
	owners = applicationOwners{}
	if allowed, err := owners.allowed(context.Background(), api, 1); allowed || err == nil {
		t.Fatal("failed lookup allowed caller")
	}
	api.fail = false
	api.app = discord.Application{Owner: &discord.User{ID: 7}}
	if allowed, err := owners.allowed(context.Background(), api, 7); !allowed || err != nil {
		t.Fatal("lookup failure was cached")
	}
}

type simulatedGuildCommands struct {
	commands   []discord.ApplicationCommandCreate
	guild      snowflake.ID
	calls      int
	operations []string
	failure    error
}

func (s *simulatedGuildCommands) SetGlobalCommands(_ snowflake.ID, commands []discord.ApplicationCommandCreate, _ ...rest.RequestOpt) ([]discord.ApplicationCommand, error) {
	s.operations = append(s.operations, "global")
	if commands == nil || len(commands) == 0 {
		panic("empty global command set")
	}
	s.commands = commands
	return make([]discord.ApplicationCommand, len(commands)), s.failure
}
func (s *simulatedGuildCommands) SetGuildCommands(_ snowflake.ID, guild snowflake.ID, commands []discord.ApplicationCommandCreate, _ ...rest.RequestOpt) ([]discord.ApplicationCommand, error) {
	s.commands = commands
	s.guild = guild
	s.calls++
	s.operations = append(s.operations, "guild")
	return make([]discord.ApplicationCommand, len(commands)), nil
}
func TestSyncDoesNotClearGlobalsOutsideTheConfirmedDevelopmentScope(t *testing.T) {
	api := &simulatedGuildCommands{}
	if _, err := syncCommands(context.Background(), api, 1, 0, nil); err == nil || api.calls != 0 {
		t.Fatal("accepted zero guild")
	}
	if _, err := syncCommands(context.Background(), api, 1, 42, operationCommands()); err != nil || api.guild != 42 || api.calls != 1 {
		t.Fatal("wrong sync scope")
	}
	if len(api.operations) != 1 || api.operations[0] != "guild" {
		t.Fatal("sync outside the confirmed app/guild touched global commands")
	}
}
func TestRuntimeScope(t *testing.T) {
	for _, name := range []string{"SAKAMOTO_GO_TOKEN", "SAKAMOTO_GO_GUILD_ID", "SAKAMOTO_GO_MODERATION_GUILD_ID", "SAKAMOTO_GO_STEAM_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("TOKEN", "test")
	if _, prod, err := runtimeToken(nil); err != nil || prod {
		t.Fatal("default must stay isolated")
	}
	if _, prod, err := runtimeToken([]string{"--production"}); prod == developmentProbes || (err != nil) != developmentProbes {
		t.Fatal("wrong build mode", err)
	}
	t.Setenv("SAKAMOTO_GO_GUILD_ID", "42")
	if _, prod, err := runtimeToken([]string{"--production"}); err == nil || prod {
		t.Fatal("mixed configuration")
	}
	if allowsGuild(0, 42) || allowsGuild(42, 43) || allowsGuild(42, 0) {
		t.Fatal("development scope leaked")
	}
	production = true
	defer func() { production = false }()
	if !allowsGuild(0, 42) || !allowsGuild(0, 43) || allowsGuild(0, 0) || !moderationEnabled(43) {
		t.Fatal("invalid production scope")
	}
	api := &simulatedGuildCommands{}
	cmds := operationCommands()
	if !strings.Contains(cmds[1].Description, "globally and to current guild") {
		t.Fatal(cmds)
	}
	if _, err := registerCommands(t.Context(), api, 1, 0, cmds); err != nil || !reflect.DeepEqual(api.operations, []string{"global"}) {
		t.Fatal(err, api.operations)
	}
	for _, cmd := range api.commands {
		if !reflect.DeepEqual(cmd.(discord.SlashCommandCreate).Contexts, []discord.InteractionContextType{discord.InteractionContextTypeGuild}) {
			t.Fatal("DM exposure")
		}
	}
	msg, err := syncCommands(t.Context(), api, 1, 43, cmds)
	if err != nil || msg != "Synced 2 commands globally.\nNo commands synced guild 43.\n\n**Note:** Restart Discord client to see changes." || api.guild != 43 || len(api.commands) != 0 || !reflect.DeepEqual(api.operations, []string{"global", "global", "guild"}) {
		t.Fatal(msg, err, api.operations)
	}
	api.failure = errors.New("offline")
	if msg, err := syncCommands(t.Context(), api, 1, 42, cmds); err == nil || !strings.Contains(msg, "Failed sync globally") || api.guild != 42 {
		t.Fatal(msg, err)
	}
}

func TestGuildRegistrationInheritsPythonTreeContexts(t *testing.T) {
	api := &simulatedGuildCommands{}
	commands := append(operationCommands(), infoCommand(), helpCommand())
	if _, err := registerCommands(t.Context(), api, 1, 42, commands); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range api.commands {
		slash := cmd.(discord.SlashCommandCreate)
		if !reflect.DeepEqual(slash.Contexts, []discord.InteractionContextType{discord.InteractionContextTypeGuild}) {
			t.Errorf("%s missing guild context", slash.Name)
		}
		if slash.Name == "shutdown" && slash.Description != "Shuts down the bot gracefully." {
			t.Errorf("shutdown description=%q", slash.Description)
		}
	}
}
