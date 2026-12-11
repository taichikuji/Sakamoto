package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
)

func (s *lobbyStore) track(ctx context.Context, id snowflake.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, "INSERT INTO lobby_active (channel_id) VALUES (?)", id.String()); err != nil {
		return err
	}
	s.active[id] = true
	return nil
}
func (s *lobbyStore) untrack(ctx context.Context, id snowflake.ID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM lobby_active WHERE channel_id=?", id.String()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM lobby_control_state WHERE channel_id=?", id.String()); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	delete(s.active, id)
	if control := s.controls[id]; control != nil {
		control.closed.Store(true)
		delete(s.controls, id)
	}
	return nil
}
func (s *lobbyStore) tracked(id snowflake.ID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[id]
}

type lobbyRoomAPI interface {
	CreateGuildChannel(snowflake.ID, discord.GuildChannelCreate, ...rest.RequestOpt) (discord.GuildChannel, error)
	UpdateMember(snowflake.ID, snowflake.ID, discord.MemberUpdate, ...rest.RequestOpt) (*discord.Member, error)
	DeleteChannel(snowflake.ID, ...rest.RequestOpt) error
}

func lobbyChannelPayload(member discord.Member, generator discord.GuildAudioChannel) discord.GuildVoiceChannelCreate {
	overwrites := slices.Clone(generator.PermissionOverwrites())
	owner, found := overwrites.Member(member.User.ID)
	if !found {
		owner.UserID = member.User.ID
	}
	granted := discord.PermissionConnect | discord.PermissionMoveMembers | discord.PermissionManageChannels
	owner.Allow |= granted
	owner.Deny &^= granted
	replaced := false
	for i, overwrite := range overwrites {
		if overwrite.Type() == discord.PermissionOverwriteTypeMember && overwrite.ID() == member.User.ID {
			overwrites[i] = owner
			replaced = true
			break
		}
	}
	if !replaced {
		overwrites = append(overwrites, owner)
	}
	parent := snowflake.ID(0)
	if id := generator.ParentID(); id != nil {
		parent = *id
	}
	return discord.GuildVoiceChannelCreate{Name: "⏲️ " + member.EffectiveName() + "'s lobby", ParentID: parent, PermissionOverwrites: overwrites}
}

// Only call for a channel returned by this creation attempt or a tracked lobby
// whose selected guild and current emptiness the event handler has verified.
func deleteTemporaryLobby(ctx context.Context, api lobbyRoomAPI, store *lobbyStore, id snowflake.ID) error {
	if err := api.DeleteChannel(id, rest.WithCtx(ctx), rest.WithReason("Dynamic channel empty")); err != nil {
		if status, _, _ := discordFailure(err); status != 404 {
			return err
		}
	}
	return store.untrack(ctx, id)
}
func createTemporaryLobby(ctx context.Context, api lobbyRoomAPI, store *lobbyStore, member discord.Member, generator discord.GuildAudioChannel, stillInGenerator func() bool, empty func(snowflake.ID) bool, postControls func(snowflake.ID) error) (snowflake.ID, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if !stillInGenerator() {
		return 0, nil
	}
	channel, err := api.CreateGuildChannel(generator.GuildID(), lobbyChannelPayload(member, generator), rest.WithCtx(ctx), rest.WithReason("Dynamic channel for "+member.EffectiveName()))
	if err != nil {
		return 0, err
	}
	id := channel.ID()
	compensate := func(cause error) (snowflake.ID, error) {
		if !empty(id) {
			return id, fmt.Errorf("new lobby is occupied; retained for reconciliation: %w", cause)
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if cleanupErr := deleteTemporaryLobby(cleanup, api, store, id); cleanupErr != nil {
			return id, errors.Join(cause, fmt.Errorf("could not clean up new lobby: %w", cleanupErr))
		}
		return 0, cause
	}
	if err = store.trackOwned(ctx, id, generator.GuildID(), member.User.ID); err != nil {
		return compensate(err)
	}
	if !stillInGenerator() {
		return compensate(errors.New("member left the generator before the move"))
	}
	if _, err = api.UpdateMember(generator.GuildID(), member.User.ID, discord.MemberUpdate{ChannelID: omit.New(&id)}, rest.WithCtx(ctx)); err != nil {
		if status, _, _ := discordFailure(err); status == 0 || status >= 500 {
			return id, fmt.Errorf("move status unknown; retained tracked lobby: %w", err)
		}
		return compensate(err)
	}
	// An occupied lobby survives a failed control-message send, as in Python.
	if postControls != nil {
		if err = postControls(id); err != nil {
			return id, err
		}
	}
	return id, nil
}
