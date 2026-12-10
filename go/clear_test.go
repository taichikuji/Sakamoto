package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type simulatedClear struct {
	pages      [][]discord.Message
	fetched    int
	bulk       [][]snowflake.ID
	individual []snowflake.ID
	failID     snowflake.ID
}

func (s *simulatedClear) GetMessages(_ snowflake.ID, _ snowflake.ID, _ snowflake.ID, _ snowflake.ID, _ int, _ ...rest.RequestOpt) ([]discord.Message, error) {
	s.fetched++
	if s.fetched > len(s.pages) {
		return nil, nil
	}
	return s.pages[s.fetched-1], nil
}
func (s *simulatedClear) DeleteMessage(_ snowflake.ID, id snowflake.ID, _ ...rest.RequestOpt) error {
	if id == s.failID {
		return errors.New("simulated delete failure")
	}
	s.individual = append(s.individual, id)
	return nil
}
func (s *simulatedClear) BulkDeleteMessages(_ snowflake.ID, ids []snowflake.ID, _ ...rest.RequestOpt) error {
	s.bulk = append(s.bulk, ids)
	return nil
}

func TestClearPermissions(t *testing.T) {
	all := discord.PermissionViewChannel | discord.PermissionReadMessageHistory | discord.PermissionManageMessages
	if got := clearPermissionError(0, all); got != "You need Manage Messages to use this command." {
		t.Fatalf("caller: %s", got)
	}
	if got := clearPermissionError(all, all&^discord.PermissionManageMessages); got != "Sakamoto needs these permissions here: Manage Messages." {
		t.Fatalf("bot: %s", got)
	}
	if got := clearPermissionError(discord.PermissionAdministrator, discord.PermissionAdministrator); got != "" {
		t.Fatal(got)
	}
}

func TestClearRecentBulkOldIndividualAndPartialFailure(t *testing.T) {
	now := time.Now()
	recent1 := snowflake.New(now.Add(-time.Hour))
	recent2 := snowflake.New(now.Add(-2 * time.Hour))
	old1 := snowflake.New(now.Add(-15 * 24 * time.Hour))
	old2 := snowflake.New(now.Add(-16 * 24 * time.Hour))
	api := &simulatedClear{pages: [][]discord.Message{{{ID: recent1}, {ID: recent2}, {ID: old1}, {ID: old2}}}, failID: old2}
	deleted, err := clearMessages(context.Background(), api, 42, 4, 0, now)
	if err == nil || deleted != 3 || len(api.bulk) != 1 || len(api.bulk[0]) != 2 || len(api.individual) != 1 || api.individual[0] != old1 {
		t.Fatalf("partial deletion=%d err=%v api=%+v", deleted, err, api)
	}
}

func TestFilteredClearPaginatesAndSkipsSystemMessages(t *testing.T) {
	now := time.Now()
	var first []discord.Message
	for i := 0; i < 100; i++ {
		first = append(first, discord.Message{ID: snowflake.New(now.Add(-time.Duration(i+1) * time.Second)), Author: discord.User{ID: 8}})
	}
	first[0].Author.ID = 7
	first[0].Type = discord.MessageTypeThreadStarterMessage
	match := discord.Message{ID: snowflake.New(now.Add(-time.Hour)), Author: discord.User{ID: 7}}
	api := &simulatedClear{pages: [][]discord.Message{first, {match}}}
	deleted, err := clearMessages(context.Background(), api, 42, 1, 7, now)
	if err != nil || deleted != 1 || api.fetched != 2 || len(api.bulk) != 0 || len(api.individual) != 1 || api.individual[0] != match.ID {
		t.Fatalf("filtered count=%d err=%v api=%+v", deleted, err, api)
	}
}

func TestClearRejectsRangeAndCancellationBeforeSideEffects(t *testing.T) {
	for _, amount := range []int{0, 101} {
		api := &simulatedClear{}
		if _, err := clearMessages(context.Background(), api, 42, amount, 0, time.Now()); err == nil || api.fetched != 0 {
			t.Fatal("range caused side effects")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	api := &simulatedClear{}
	if _, err := clearMessages(ctx, api, 42, 1, 0, time.Now()); !errors.Is(err, context.Canceled) || api.fetched != 0 {
		t.Fatal("cancelled operation ran")
	}
}
