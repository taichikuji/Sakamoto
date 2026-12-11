package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type lobbyControlFixtureAPI struct {
	overwrites discord.PermissionOverwrites
	updates    int
	failure    bool
}

func (a *lobbyControlFixtureAPI) GetChannel(snowflake.ID, ...rest.RequestOpt) (discord.Channel, error) {
	data, _ := json.Marshal(map[string]any{"id": "20", "guild_id": "42", "type": 2, "name": "room", "permission_overwrites": a.overwrites})
	var channel discord.GuildVoiceChannel
	err := json.Unmarshal(data, &channel)
	return channel, err
}
func (a *lobbyControlFixtureAPI) GetRoles(snowflake.ID, ...rest.RequestOpt) ([]discord.Role, error) {
	return []discord.Role{{ID: 42}, {ID: 8}}, nil
}
func (a *lobbyControlFixtureAPI) GetMember(_ snowflake.ID, id snowflake.ID, _ ...rest.RequestOpt) (*discord.Member, error) {
	if id == 12 {
		return nil, fixtureDiscordError(404)
	}
	return &discord.Member{User: discord.User{ID: id}}, nil
}
func (a *lobbyControlFixtureAPI) UpdateChannel(_ snowflake.ID, update discord.ChannelUpdate, _ ...rest.RequestOpt) (discord.Channel, error) {
	a.updates++
	if a.failure {
		return nil, errors.New("update status unknown")
	}
	a.overwrites = discord.PermissionOverwrites(*update.(discord.GuildVoiceChannelUpdate).PermissionOverwrites)
	return a.GetChannel(20)
}

func TestLobbyControlsMatchPinnedPythonAndSurviveRestart(t *testing.T) {
	input, err := os.ReadFile("testdata/lobby.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		ControlEmbed discord.Embed
		Controls     struct {
			Before, Locked, Unlocked                       json.RawMessage
			InitialButtons, LockedButtons, UnlockedButtons []struct {
				Label    string
				Style    int
				Disabled bool
			}
			Rename struct {
				Title, Label, Placeholder string
				Min, Max, Style           int
				Required                  bool
			}
		}
	}
	if err = json.Unmarshal(input, &fixture); err != nil {
		t.Fatal(err)
	}
	var before []discord.UnmarshalPermissionOverwrite
	if err = json.Unmarshal(fixture.Controls.Before, &before); err != nil {
		t.Fatal(err)
	}
	api := &lobbyControlFixtureAPI{}
	for _, v := range before {
		api.overwrites = append(api.overwrites, v.PermissionOverwrite)
	}
	path := filepath.Join(t.TempDir(), "dev.sqlite")
	db, err := openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newLobbyStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.trackOwned(t.Context(), 20, 42, 7); err != nil {
		t.Fatal(err)
	}
	view := store.control(20)
	assertOverwrites := func(want json.RawMessage) {
		t.Helper()
		gotJSON, _ := json.Marshal(api.overwrites)
		var got, expected any
		_ = json.Unmarshal(gotJSON, &got)
		_ = json.Unmarshal(want, &expected)
		if !reflect.DeepEqual(got, expected) {
			t.Fatalf("overwrites %s want %s", gotJSON, want)
		}
	}
	assertButtons := func(locked bool, want []struct {
		Label    string
		Style    int
		Disabled bool
	}) {
		t.Helper()
		row := lobbyButtons(20, locked)[0].(discord.ActionRowComponent)
		for i, c := range row.Components {
			button := c.(discord.ButtonComponent)
			if button.Label != want[i].Label || int(button.Style) != want[i].Style || button.Disabled != want[i].Disabled {
				t.Fatal("button differs", button)
			}
		}
	}
	assertButtons(false, fixture.Controls.InitialButtons)
	if got := lobbyControlMessage(7, 20, false).Embeds[0]; !reflect.DeepEqual(got, fixture.ControlEmbed) {
		t.Fatal("control embed differs")
	}
	if err = view.setLocked(t.Context(), api, true); err != nil {
		t.Fatal(err)
	}
	assertOverwrites(fixture.Controls.Locked)
	assertButtons(true, fixture.Controls.LockedButtons)
	// Concurrent repeated locks keep the first snapshot; Python clears it here.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := view.setLocked(t.Context(), api, true); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(view.saved) != 3 {
		t.Fatal("stale lock replaced original snapshot")
	}
	db.Close()
	db, err = openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err = newLobbyStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	view = store.control(20)
	if view == nil || view.owner != 7 || view.guild != 42 || !view.locked || len(view.saved) != 3 {
		t.Fatal("ownership/restoration lost after restart")
	}
	if err = view.setLocked(t.Context(), api, false); err != nil {
		t.Fatal(err)
	}
	assertOverwrites(fixture.Controls.Unlocked)
	assertButtons(false, fixture.Controls.UnlockedButtons)
	modal := lobbyRenameModal(20)
	label := modal.Components[0].(discord.LabelComponent)
	field := label.Component.(discord.TextInputComponent)
	want := fixture.Controls.Rename
	if modal.Title != want.Title || label.Label != want.Label || field.Placeholder != want.Placeholder || *field.MinLength != want.Min || field.MaxLength != want.Max || field.Required != want.Required || int(field.Style) != want.Style {
		t.Fatal("rename fields differ")
	}
}
func TestLobbyControlFailuresRetainCleanupIntent(t *testing.T) {
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := newLobbyStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.trackOwned(t.Context(), 20, 42, 7); err != nil {
		t.Fatal(err)
	}
	view := store.control(20)
	api := &lobbyControlFixtureAPI{failure: true}
	if err = view.setLocked(t.Context(), api, true); err == nil || !view.locked || len(view.saved) != 1 {
		t.Fatal("unknown lock result lost snapshot")
	}
	api.failure = false
	if err = view.setLocked(t.Context(), api, false); err != nil || view.locked || len(view.saved) != 0 {
		t.Fatal("unknown lock could not be undone")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	before := api.updates
	if err = view.setLocked(ctx, api, true); err == nil || api.updates != before {
		t.Fatal("cancelled persistence changed Discord")
	}
	if err = store.untrack(t.Context(), 20); err != nil {
		t.Fatal(err)
	}
	before = api.updates
	if err = view.setLocked(t.Context(), api, true); err == nil || api.updates != before {
		t.Fatal("stale control modified deleted lobby")
	}
}
