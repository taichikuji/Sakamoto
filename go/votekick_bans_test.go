package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type rejoinFixtureAPI struct {
	guild                   snowflake.ID
	overwrite               discord.MemberPermissionOverwrite
	updates, deletes, reads int
	failure                 bool
}

func (a *rejoinFixtureAPI) GetChannel(snowflake.ID, ...rest.RequestOpt) (discord.Channel, error) {
	a.reads++
	input, _ := json.Marshal(map[string]any{"id": "20", "guild_id": a.guild.String(), "type": 2, "name": "room", "permission_overwrites": []discord.PermissionOverwrite{a.overwrite}})
	var channel discord.GuildVoiceChannel
	err := json.Unmarshal(input, &channel)
	return channel, err
}
func (a *rejoinFixtureAPI) UpdatePermissionOverwrite(_, _ snowflake.ID, update discord.PermissionOverwriteUpdate, _ ...rest.RequestOpt) error {
	a.updates++
	v := update.(discord.MemberPermissionOverwriteUpdate)
	a.overwrite.Allow, a.overwrite.Deny = *v.Allow, *v.Deny
	if a.failure {
		return errors.New("connection interrupted after request")
	}
	return nil
}
func (a *rejoinFixtureAPI) DeletePermissionOverwrite(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error {
	a.deletes++
	a.overwrite = discord.MemberPermissionOverwrite{UserID: 7}
	return nil
}

func TestRejoinBanMatchesPinnedPythonAndSurvivesRestart(t *testing.T) {
	input, err := os.ReadFile("testdata/votekick-bans.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Previous *bool
		Other    bool
		Deadline float64
		Blocked  struct{ Allow, Deny string }
		Restored *struct{ Allow, Deny string }
	}
	if err = json.Unmarshal(input, &cases); err != nil {
		t.Fatal(err)
	}
	for i, tt := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dev.sqlite")
			db, err := openMigrationDatabase(path)
			if err != nil {
				t.Fatal(err)
			}
			bans, err := newRejoinBans(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			api := &rejoinFixtureAPI{guild: 42, overwrite: discord.MemberPermissionOverwrite{UserID: 7}}
			if tt.Other {
				api.overwrite.Allow |= discord.PermissionSendMessages
			}
			if tt.Previous != nil {
				if *tt.Previous {
					api.overwrite.Allow |= discord.PermissionConnect
				} else {
					api.overwrite.Deny |= discord.PermissionConnect
				}
			}
			record, err := bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0))
			if err != nil || record.expires != tt.Deadline {
				t.Fatal("wrong persisted deadline", record, err)
			}
			if fmt.Sprint(uint64(api.overwrite.Allow)) != tt.Blocked.Allow || fmt.Sprint(uint64(api.overwrite.Deny)) != tt.Blocked.Deny {
				t.Fatal("block permissions differ")
			}
			bans.close()
			db.Close()
			db, err = openMigrationDatabase(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			bans, err = newRejoinBans(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			pending := bans.pending()
			if len(pending) != 1 {
				t.Fatal("cleanup lost across restart")
			}
			if err = bans.expire(t.Context(), api, 42, pending[0]); err != nil {
				t.Fatal(err)
			}
			if tt.Restored == nil {
				if api.deletes != 1 || api.overwrite.Allow != 0 || api.overwrite.Deny != 0 {
					t.Fatal("empty overwrite not removed")
				}
			} else if fmt.Sprint(uint64(api.overwrite.Allow)) != tt.Restored.Allow || fmt.Sprint(uint64(api.overwrite.Deny)) != tt.Restored.Deny {
				t.Fatal("restored permissions differ")
			}
			if len(bans.pending()) != 0 {
				t.Fatal("cleaned record retained")
			}
		})
	}
}
func TestRejoinBanReplacementInvalidatesOldCallbacks(t *testing.T) {
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	bans, err := newRejoinBans(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	api := &rejoinFixtureAPI{guild: 42, overwrite: discord.MemberPermissionOverwrite{UserID: 7, Allow: discord.PermissionConnect}}
	first, err := bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0))
	if err != nil {
		t.Fatal(err)
	}
	second, err := bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0))
	if err != nil || !second.previous.Valid || !second.previous.Bool {
		t.Fatal("replacement lost original permission")
	}
	before := api.updates
	if err = bans.expire(t.Context(), api, 42, first); err != nil || api.updates != before || len(bans.pending()) != 1 {
		t.Fatal("old callback changed replacement")
	}
	if err = bans.expire(t.Context(), api, 42, second); err != nil || !api.overwrite.Allow.Has(discord.PermissionConnect) {
		t.Fatal("replacement did not restore original")
	}
	// Concurrent callbacks for the same record restore/delete it only once.
	record, err := bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0))
	if err != nil {
		t.Fatal(err)
	}
	before = api.updates
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if err := bans.expire(t.Context(), api, 42, record); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if api.updates != before+1 {
		t.Fatal("duplicate restoration")
	}
}
func TestRejoinBanUnknownErrorsKeepIntentAndRespectExternalChanges(t *testing.T) {
	db, err := openMigrationDatabase(filepath.Join(t.TempDir(), "dev.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	bans, err := newRejoinBans(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	api := &rejoinFixtureAPI{guild: 42, overwrite: discord.MemberPermissionOverwrite{UserID: 7, Allow: discord.PermissionConnect}, failure: true}
	record, err := bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0))
	if err == nil || record == nil || len(bans.pending()) != 1 {
		t.Fatal("unknown write lost cleanup intent")
	}
	if err = bans.expire(t.Context(), api, 42, record); err == nil || len(bans.pending()) != 1 {
		t.Fatal("failed cleanup dropped record")
	}
	api.failure = false
	api.overwrite.Allow |= discord.PermissionConnect
	api.overwrite.Deny &^= discord.PermissionConnect
	before := api.updates
	if err = bans.expire(t.Context(), api, 42, record); err != nil || api.updates != before || len(bans.pending()) != 0 {
		t.Fatal("overwrote a moderator's newer permission")
	}
	api.guild = 99
	if record, err = bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0)); err == nil || record != nil {
		t.Fatal("applied outside test guild")
	}
	api.guild = 42
	record, err = bans.apply(t.Context(), api, 42, 20, 7, time.Unix(1060, 0))
	if err != nil {
		t.Fatal(err)
	}
	bans.close()
	before = api.reads
	if err = bans.expire(context.Background(), api, 42, record); err != nil || api.reads != before {
		t.Fatal("closed service callback touched Discord")
	}
}
