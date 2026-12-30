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
	commands     []discord.ApplicationCommandCreate
	guild        snowflake.ID
	calls        int
	globals      []discord.ApplicationCommand
	operations   []string
	failure      error
	clearFailure error
	remain       bool
}

func (s *simulatedGuildCommands) GetGlobalCommands(application snowflake.ID, _ bool, _ ...rest.RequestOpt) ([]discord.ApplicationCommand, error) {
	if application != developmentApplication {
		panic("global read escaped the development application")
	}
	s.operations = append(s.operations, "inspect")
	return s.globals, s.failure
}
func (s *simulatedGuildCommands) SetGlobalCommands(application snowflake.ID, commands []discord.ApplicationCommandCreate, _ ...rest.RequestOpt) ([]discord.ApplicationCommand, error) {
	if application != developmentApplication || commands == nil || len(commands) != 0 {
		panic("global mutation must only clear the development application")
	}
	s.operations = append(s.operations, "clear")
	if s.clearFailure != nil {
		return nil, s.clearFailure
	}
	if !s.remain {
		s.globals = nil
	}
	return s.globals, nil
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
	if _, err := syncTestGuild(context.Background(), api, 1, 0, nil); err == nil || api.calls != 0 {
		t.Fatal("accepted zero guild")
	}
	if _, err := syncTestGuild(context.Background(), api, 1, 42, operationCommands()); err != nil || api.guild != 42 || api.calls != 1 {
		t.Fatal("wrong sync scope")
	}
	if len(api.operations) != 1 || api.operations[0] != "guild" {
		t.Fatal("sync outside the confirmed app/guild touched global commands")
	}
	for _, scope := range [][2]snowflake.ID{{developmentApplication, 42}, {1, developmentGuild}} {
		api := &simulatedGuildCommands{}
		if _, err := syncTestGuild(t.Context(), api, scope[0], scope[1], nil); err != nil || !reflect.DeepEqual(api.operations, []string{"guild"}) {
			t.Fatal("only one side of the cleanup scope matched", err, api.operations)
		}
	}
}

func TestSyncRemovesRecurringDevelopmentGlobalsBeforeGuildReplacement(t *testing.T) {
	api := &simulatedGuildCommands{globals: make([]discord.ApplicationCommand, 3)}
	for _, want := range [][]string{{"inspect", "clear", "guild"}, {"inspect", "guild"}, {"inspect", "clear", "guild"}} {
		api.operations = nil
		message, err := syncTestGuild(t.Context(), api, developmentApplication, developmentGuild, operationCommands())
		if err != nil || !reflect.DeepEqual(api.operations, want) || len(api.globals) != 0 || !strings.HasPrefix(message, "Synced 2 commands guild ") {
			t.Fatalf("recurring cleanup: error=%v operations=%v globals=%v response=%q", err, api.operations, api.globals, message)
		}
		if len(want) == 2 {
			// Simulate an older process registering globals again after a sync.
			api.globals = make([]discord.ApplicationCommand, 1)
		}
	}
}

func TestCommandReconciliationDoesNotReportSuccessAfterCleanupFailure(t *testing.T) {
	for _, api := range []*simulatedGuildCommands{
		{failure: errors.New("offline")},
		{globals: make([]discord.ApplicationCommand, 1), clearFailure: errors.New("forbidden")},
		{globals: make([]discord.ApplicationCommand, 1), remain: true},
	} {
		if _, err := replaceTestGuildCommands(t.Context(), api, developmentApplication, developmentGuild, operationCommands()); err == nil || api.calls != 0 {
			t.Fatal("guild registration continued after global cleanup failed")
		}
	}
}

func TestGuildRegistrationInheritsPythonTreeContexts(t *testing.T) {
	api := &simulatedGuildCommands{}
	commands := append(operationCommands(), infoCommand(), helpCommand())
	if _, err := replaceTestGuildCommands(t.Context(), api, 1, 42, commands); err != nil {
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
