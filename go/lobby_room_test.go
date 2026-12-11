package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type lobbyFixtureAPI struct {
	createErr, moveErr, deleteErr error
	created, moved, deleted       int
	afterCreate                   func()
}

func (a *lobbyFixtureAPI) CreateGuildChannel(snowflake.ID, discord.GuildChannelCreate, ...rest.RequestOpt) (discord.GuildChannel, error) {
	a.created++
	if a.createErr != nil {
		return nil, a.createErr
	}
	var channel discord.GuildVoiceChannel
	_ = json.Unmarshal([]byte(`{"id":"20","guild_id":"42","type":2,"name":"room"}`), &channel)
	if a.afterCreate != nil {
		a.afterCreate()
	}
	return channel, nil
}
func (a *lobbyFixtureAPI) UpdateMember(snowflake.ID, snowflake.ID, discord.MemberUpdate, ...rest.RequestOpt) (*discord.Member, error) {
	a.moved++
	return &discord.Member{}, a.moveErr
}
func (a *lobbyFixtureAPI) DeleteChannel(snowflake.ID, ...rest.RequestOpt) error {
	a.deleted++
	return a.deleteErr
}
func lobbyGeneratorFixture(t *testing.T) discord.GuildVoiceChannel {
	t.Helper()
	var generator discord.GuildVoiceChannel
	if err := json.Unmarshal([]byte(`{"id":"11","guild_id":"42","type":2,"name":"Generator","parent_id":"25","permission_overwrites":[{"id":"42","type":0,"allow":"2048","deny":"1048576"},{"id":"7","type":1,"allow":"1024","deny":"16"}]}`), &generator); err != nil {
		t.Fatal(err)
	}
	return generator
}

func TestLobbyCreatePayloadMatchesPinnedPython(t *testing.T) {
	input, err := os.ReadFile("testdata/lobby.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ CreatePayload any }
	if err = json.Unmarshal(input, &fixture); err != nil {
		t.Fatal(err)
	}
	generator := lobbyGeneratorFixture(t)
	before, _ := json.Marshal(generator.PermissionOverwrites())
	name := "Lobby Owner"
	member := discord.Member{User: discord.User{ID: 7}, Nick: &name}
	payload := lobbyChannelPayload(member, generator)
	encoded, _ := json.Marshal(payload)
	var got any
	_ = json.Unmarshal(encoded, &got)
	// Python passes the category's numeric ID; the SDK uses its decimal string.
	// Compare the same ID value, without dropping any permission/category field.
	if expected, ok := fixture.CreatePayload.(map[string]any); ok {
		expected["parent_id"] = fmt.Sprint(expected["parent_id"])
	}
	if !reflect.DeepEqual(got, fixture.CreatePayload) {
		t.Fatalf("creation payload %s want %v", encoded, fixture.CreatePayload)
	}
	after, _ := json.Marshal(generator.PermissionOverwrites())
	if string(before) != string(after) {
		t.Fatal("generator overwrites were mutated")
	}
}
func TestLobbyCreationCompensationAndOccupiedRoom(t *testing.T) {
	for _, tt := range []struct {
		name                                                           string
		moveFailure, controlsFailure, leave, cancel, unknown, occupied bool
		wantID                                                         snowflake.ID
		wantMove, wantDelete                                           int
	}{{name: "success", wantID: 20, wantMove: 1}, {name: "move denied", moveFailure: true, wantMove: 1, wantDelete: 1}, {name: "move unknown", moveFailure: true, unknown: true, wantID: 20, wantMove: 1}, {name: "room occupied during creation", leave: true, occupied: true, wantID: 20}, {name: "control send failure", controlsFailure: true, wantID: 20, wantMove: 1}, {name: "left while creating", leave: true, wantDelete: 1}, {name: "cancel after creation", cancel: true, wantDelete: 1}} {
		t.Run(tt.name, func(t *testing.T) {
			db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			store, err := newLobbyStore(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			inGenerator := true
			api := &lobbyFixtureAPI{afterCreate: func() {
				if tt.leave {
					inGenerator = false
				}
				if tt.cancel {
					cancel()
				}
			}}
			if tt.moveFailure {
				api.moveErr = fixtureDiscordError(403)
				if tt.unknown {
					api.moveErr = errors.New("move status unknown")
				}
			}
			controls := 0
			post := func(snowflake.ID) error {
				controls++
				if tt.controlsFailure {
					return errors.New("send failed")
				}
				return nil
			}
			id, err := createTemporaryLobby(ctx, api, store, discord.Member{User: discord.User{ID: 7}}, lobbyGeneratorFixture(t), func() bool { return inGenerator }, func(snowflake.ID) bool { return !tt.occupied }, post)
			if id != tt.wantID || api.moved != tt.wantMove || api.deleted != tt.wantDelete || store.tracked(20) != (tt.wantID != 0) {
				t.Fatalf("id=%s move=%d delete=%d tracked=%t err=%v", id, api.moved, api.deleted, store.tracked(20), err)
			}
			if tt.wantMove == 0 && controls != 0 || tt.moveFailure && controls != 0 {
				t.Fatal("controls sent before a successful move")
			}
			if owner := store.control(20); (owner != nil) != (tt.wantID != 0) || owner != nil && owner.owner != 7 {
				t.Fatal("ownership did not follow creation/cleanup")
			}
			if tt.name == "success" && err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestLobbyDeleteFailureAndTrackingRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dev.sqlite")
	db, err := openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	store, err := newLobbyStore(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.track(t.Context(), 20); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = openMigrationDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err = newLobbyStore(t.Context(), db)
	if err != nil || !store.tracked(20) {
		t.Fatal("tracking lost after restart")
	}
	api := &lobbyFixtureAPI{deleteErr: fixtureDiscordError(403)}
	if err = deleteTemporaryLobby(t.Context(), api, store, 20); err == nil || !store.tracked(20) {
		t.Fatal("failed delete discarded cleanup tracking")
	}
	api.deleteErr = fixtureDiscordError(404)
	if err = deleteTemporaryLobby(t.Context(), api, store, 20); err != nil || store.tracked(20) {
		t.Fatal("already deleted channel retained")
	}
}
