package main

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type rejoinBan struct {
	channel, member snowflake.ID
	expires         float64
	previous        sql.NullBool
}
type rejoinBans struct {
	mu      sync.Mutex
	db      *sql.DB
	records map[[2]snowflake.ID]*rejoinBan
	closed  bool
}

func newRejoinBans(ctx context.Context, db *sql.DB) (*rejoinBans, error) {
	if db == nil {
		return nil, errors.New("votekick database unavailable")
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS votekick_bans (channel_id INTEGER NOT NULL,member_id INTEGER NOT NULL,expires_at REAL NOT NULL,previous_connect INTEGER,PRIMARY KEY(channel_id,member_id))`); err != nil {
		return nil, err
	}
	s := &rejoinBans{db: db, records: make(map[[2]snowflake.ID]*rejoinBan)}
	rows, err := db.QueryContext(ctx, "SELECT channel_id,member_id,expires_at,previous_connect FROM votekick_bans")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		record := &rejoinBan{}
		if err = rows.Scan(&record.channel, &record.member, &record.expires, &record.previous); err != nil {
			return nil, err
		}
		s.records[[2]snowflake.ID{record.channel, record.member}] = record
	}
	return s, rows.Err()
}

type rejoinBanAPI interface {
	GetChannel(snowflake.ID, ...rest.RequestOpt) (discord.Channel, error)
	UpdatePermissionOverwrite(snowflake.ID, snowflake.ID, discord.PermissionOverwriteUpdate, ...rest.RequestOpt) error
	DeletePermissionOverwrite(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error
}

func memberConnect(overwrite discord.MemberPermissionOverwrite) sql.NullBool {
	if overwrite.Allow.Has(discord.PermissionConnect) {
		return sql.NullBool{Bool: true, Valid: true}
	}
	if overwrite.Deny.Has(discord.PermissionConnect) {
		return sql.NullBool{Valid: true}
	}
	return sql.NullBool{}
}
func (s *rejoinBans) apply(ctx context.Context, api rejoinBanAPI, guild, channel, member snowflake.ID, until time.Time) (*rejoinBan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || ctx.Err() != nil {
		return nil, errors.New("rejoin ban store closed or cancelled")
	}
	value, err := api.GetChannel(channel, rest.WithCtx(ctx))
	if err != nil {
		return nil, err
	}
	audio, ok := value.(discord.GuildAudioChannel)
	if !ok || audio.GuildID() != guild || guild == 0 {
		return nil, errors.New("rejoin ban channel is not in the expected guild")
	}
	overwrite, _ := audio.PermissionOverwrites().Member(member)
	previous := memberConnect(overwrite)
	key := [2]snowflake.ID{channel, member}
	// An extension of our current denial must retain its original baseline.
	if old := s.records[key]; old != nil && previous.Valid && !previous.Bool {
		previous = old.previous
	}
	record := &rejoinBan{channel: channel, member: member, expires: float64(until.UnixNano()) / float64(time.Second), previous: previous}
	if _, err = s.db.ExecContext(ctx, "INSERT OR REPLACE INTO votekick_bans (channel_id,member_id,expires_at,previous_connect) VALUES (?,?,?,?)", channel.String(), member.String(), record.expires, previous); err != nil {
		return nil, err
	}
	s.records[key] = record // identity invalidates older callbacks, even at the same deadline.
	allow, deny := overwrite.Allow&^discord.PermissionConnect, overwrite.Deny|discord.PermissionConnect
	err = api.UpdatePermissionOverwrite(channel, member, discord.MemberPermissionOverwriteUpdate{Allow: &allow, Deny: &deny}, rest.WithCtx(ctx))
	// Return persisted intent even when the network result is unknown: schedule cleanup.
	return record, err
}
func (s *rejoinBans) expire(ctx context.Context, api rejoinBanAPI, guild snowflake.ID, record *rejoinBan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || ctx.Err() != nil {
		return nil
	}
	key := [2]snowflake.ID{record.channel, record.member}
	if s.records[key] != record {
		return nil
	}
	value, err := api.GetChannel(record.channel, rest.WithCtx(ctx))
	if err != nil {
		if status, _, _ := discordFailure(err); status != 404 {
			return err
		}
	} else {
		channel, ok := value.(discord.GuildAudioChannel)
		if !ok || !allowsGuild(guild, channel.GuildID()) {
			return errors.New("cleanup channel is not in the expected guild")
		}
		overwrite, _ := channel.PermissionOverwrites().Member(record.member)
		current := memberConnect(overwrite)
		if current.Valid && !current.Bool {
			allow, deny := overwrite.Allow&^discord.PermissionConnect, overwrite.Deny&^discord.PermissionConnect
			if record.previous.Valid {
				if record.previous.Bool {
					allow |= discord.PermissionConnect
				} else {
					deny |= discord.PermissionConnect
				}
			}
			if allow == 0 && deny == 0 {
				err = api.DeletePermissionOverwrite(record.channel, record.member, rest.WithCtx(ctx))
			} else {
				err = api.UpdatePermissionOverwrite(record.channel, record.member, discord.MemberPermissionOverwriteUpdate{Allow: &allow, Deny: &deny}, rest.WithCtx(ctx))
			}
			if err != nil {
				if status, _, _ := discordFailure(err); status != 404 {
					return err
				}
			}
		}
	}
	if _, err = s.db.ExecContext(ctx, "DELETE FROM votekick_bans WHERE channel_id=? AND member_id=? AND expires_at=?", record.channel.String(), record.member.String(), record.expires); err != nil {
		return err
	}
	delete(s.records, key)
	return nil
}
func (s *rejoinBans) pending() []*rejoinBan {
	s.mu.Lock()
	defer s.mu.Unlock()
	records := make([]*rejoinBan, 0, len(s.records))
	for _, record := range s.records {
		records = append(records, record)
	}
	return records
}

func (s *rejoinBans) close() { s.mu.Lock(); s.closed = true; s.mu.Unlock() }
