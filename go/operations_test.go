package main

import (
	"context"
	"errors"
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
	guild snowflake.ID
	calls int
}

func (s *simulatedGuildCommands) SetGuildCommands(_ snowflake.ID, guild snowflake.ID, commands []discord.ApplicationCommandCreate, _ ...rest.RequestOpt) ([]discord.ApplicationCommand, error) {
	s.guild = guild
	s.calls++
	return make([]discord.ApplicationCommand, len(commands)), nil
}
func TestSyncCannotTargetGlobalScope(t *testing.T) {
	api := &simulatedGuildCommands{}
	if _, err := syncTestGuild(context.Background(), api, 1, 0, nil); err == nil || api.calls != 0 {
		t.Fatal("accepted zero guild")
	}
	if _, err := syncTestGuild(context.Background(), api, 1, 42, operationCommands()); err != nil || api.guild != 42 || api.calls != 1 {
		t.Fatal("wrong sync scope")
	}
}
