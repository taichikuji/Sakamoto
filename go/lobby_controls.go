package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type connectSnapshot struct {
	ID      snowflake.ID
	Kind    discord.PermissionOverwriteType
	Connect int
}
type lobbyControls struct {
	mu                    sync.Mutex
	db                    *sql.DB
	guild, channel, owner snowflake.ID
	locked                bool
	saved                 []connectSnapshot
	closed                atomic.Bool
}

func lobbyButtons(channel snowflake.ID, locked bool) []discord.LayoutComponent {
	prefix := "lobby:" + channel.String() + ":"
	return []discord.LayoutComponent{discord.NewActionRow(discord.NewDangerButton("Lock", prefix+"lock").WithDisabled(locked), discord.NewSuccessButton("Unlock", prefix+"unlock").WithDisabled(!locked), discord.NewPrimaryButton("Rename", prefix+"rename"))}
}
func lobbyControlMessage(owner, channel snowflake.ID, locked bool) discord.MessageCreate {
	return discord.MessageCreate{Embeds: []discord.Embed{{Type: discord.EmbedTypeRich, Title: ":control_knobs: Voice Control", Description: fmt.Sprintf("Welcome to your temporary channel, <@%s>.\nUse the buttons below to manage it.", owner), Color: 0xFF3351}}, Components: lobbyButtons(channel, locked), AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}
}
func lobbyRenameModal(channel snowflake.ID) discord.ModalCreate {
	input := discord.NewShortTextInput("name").WithRequired(true).WithPlaceholder("My Cool Channel").WithMinLength(1).WithMaxLength(100)
	return discord.NewModalCreate("lobby:"+channel.String()+":name", "Rename Channel", discord.NewLabel("New Name", input))
}
func (v *lobbyControls) save(ctx context.Context, locked bool, saved []connectSnapshot) error {
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	result, err := v.db.ExecContext(ctx, "UPDATE lobby_control_state SET locked=?,snapshot=? WHERE channel_id=? AND owner_id=?", locked, string(data), v.channel.String(), v.owner.String())
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("lobby ownership is no longer tracked")
	}
	v.locked, v.saved = locked, saved
	return nil
}
func (s *lobbyStore) trackOwned(ctx context.Context, id, guild, owner snowflake.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO lobby_active (channel_id) VALUES (?)", id.String()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO lobby_control_state (channel_id,guild_id,owner_id,locked,snapshot) VALUES (?,?,?,0,'[]')", id.String(), guild.String(), owner.String()); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.active[id] = true
	s.controls[id] = &lobbyControls{db: s.db, guild: guild, channel: id, owner: owner}
	return nil
}
func (s *lobbyStore) control(id snowflake.ID) *lobbyControls {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.controls[id]
}

type lobbyControlAPI interface {
	GetChannel(snowflake.ID, ...rest.RequestOpt) (discord.Channel, error)
	GetRoles(snowflake.ID, ...rest.RequestOpt) ([]discord.Role, error)
	GetMember(snowflake.ID, snowflake.ID, ...rest.RequestOpt) (*discord.Member, error)
	UpdateChannel(snowflake.ID, discord.ChannelUpdate, ...rest.RequestOpt) (discord.Channel, error)
}

func overwriteBits(overwrite discord.PermissionOverwrite) (discord.Permissions, discord.Permissions) {
	switch v := overwrite.(type) {
	case discord.RolePermissionOverwrite:
		return v.Allow, v.Deny
	case discord.MemberPermissionOverwrite:
		return v.Allow, v.Deny
	}
	return 0, 0
}
func connectOverwrite(overwrites discord.PermissionOverwrites, snapshot connectSnapshot, connect int) discord.PermissionOverwrites {
	allow, deny := discord.Permissions(0), discord.Permissions(0)
	index := -1
	for i, overwrite := range overwrites {
		if overwrite.ID() == snapshot.ID && overwrite.Type() == snapshot.Kind {
			index = i
			allow, deny = overwriteBits(overwrite)
			break
		}
	}
	allow &^= discord.PermissionConnect
	deny &^= discord.PermissionConnect
	if connect == 1 {
		allow |= discord.PermissionConnect
	} else if connect == 0 {
		deny |= discord.PermissionConnect
	}
	var overwrite discord.PermissionOverwrite
	if snapshot.Kind == discord.PermissionOverwriteTypeRole {
		overwrite = discord.RolePermissionOverwrite{RoleID: snapshot.ID, Allow: allow, Deny: deny}
	} else {
		overwrite = discord.MemberPermissionOverwrite{UserID: snapshot.ID, Allow: allow, Deny: deny}
	}
	if index < 0 {
		return append(overwrites, overwrite)
	}
	overwrites[index] = overwrite
	return overwrites
}

// Serialize stale/concurrent clicks and retain the original restoration snapshot.
// One channel PATCH applies the permission changes atomically instead of leaving
// Python's partially locked set when a later per-target request fails.
func (v *lobbyControls) setLocked(ctx context.Context, api lobbyControlAPI, lock bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed.Load() {
		return errors.New("lobby is closed")
	}
	value, err := api.GetChannel(v.channel, rest.WithCtx(ctx))
	if err != nil {
		return err
	}
	channel, ok := value.(discord.GuildAudioChannel)
	if !ok || channel.GuildID() != v.guild {
		return errors.New("lobby channel is unavailable")
	}
	overwrites := slices.Clone(channel.PermissionOverwrites())
	saved := v.saved
	if lock && !v.locked {
		roles, err := api.GetRoles(v.guild, rest.WithCtx(ctx))
		if err != nil {
			return err
		}
		known := make(map[snowflake.ID]bool)
		for _, role := range roles {
			known[role.ID] = true
		}
		if !known[v.guild] {
			return errors.New("default role is unavailable")
		}
		if _, ok := overwrites.Role(v.guild); !ok {
			overwrites = append(overwrites, discord.RolePermissionOverwrite{RoleID: v.guild})
		}
		for _, overwrite := range overwrites {
			if overwrite.Type() == discord.PermissionOverwriteTypeMember && overwrite.ID() == v.owner {
				continue
			}
			allow, deny := overwriteBits(overwrite)
			if overwrite.ID() != v.guild && !allow.Has(discord.PermissionConnect) {
				continue
			}
			if overwrite.Type() == discord.PermissionOverwriteTypeRole {
				if !known[overwrite.ID()] {
					continue
				}
			} else if overwrite.Type() == discord.PermissionOverwriteTypeMember {
				if _, err := api.GetMember(v.guild, overwrite.ID(), rest.WithCtx(ctx)); err != nil {
					if status, _, _ := discordFailure(err); status == 404 {
						continue
					}
					return err
				}
			} else {
				continue
			}
			previous := -1
			if allow.Has(discord.PermissionConnect) {
				previous = 1
			} else if deny.Has(discord.PermissionConnect) {
				previous = 0
			}
			saved = append(saved, connectSnapshot{ID: overwrite.ID(), Kind: overwrite.Type(), Connect: previous})
		}
		// Persist intent before Discord so even an unknown network result retains
		// enough information to undo it after a process restart.
		if err = v.save(ctx, true, saved); err != nil {
			return err
		}
	}
	for _, snapshot := range saved {
		connect := snapshot.Connect
		if lock {
			connect = 0
		}
		overwrites = connectOverwrite(overwrites, snapshot, connect)
	}
	updated := []discord.PermissionOverwrite(overwrites)
	if _, err = api.UpdateChannel(v.channel, discord.GuildVoiceChannelUpdate{PermissionOverwrites: &updated}, rest.WithCtx(ctx)); err != nil {
		return err
	}
	if !lock {
		return v.save(ctx, false, nil)
	}
	return nil
}
