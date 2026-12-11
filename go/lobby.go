package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
)

type lobbyStore struct {
	mu         sync.Mutex
	db         *sql.DB
	generators map[snowflake.ID]snowflake.ID
	active     map[snowflake.ID]bool
	controls   map[snowflake.ID]*lobbyControls
}

func newLobbyStore(ctx context.Context, db *sql.DB) (*lobbyStore, error) {
	if db == nil {
		return nil, errors.New("lobby database unavailable")
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS lobby_generator (guild_id INTEGER PRIMARY KEY,channel_id INTEGER NOT NULL)`); err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS lobby_active (channel_id INTEGER PRIMARY KEY)`); err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS lobby_control_state (channel_id INTEGER PRIMARY KEY,guild_id INTEGER NOT NULL,owner_id INTEGER NOT NULL,locked INTEGER NOT NULL,snapshot TEXT NOT NULL)`); err != nil {
		return nil, err
	}
	s := &lobbyStore{db: db, generators: make(map[snowflake.ID]snowflake.ID), active: make(map[snowflake.ID]bool), controls: make(map[snowflake.ID]*lobbyControls)}
	rows, err := db.QueryContext(ctx, "SELECT guild_id,channel_id FROM lobby_generator")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var guild, channel snowflake.ID
		if err = rows.Scan(&guild, &channel); err != nil {
			return nil, err
		}
		s.generators[guild] = channel
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	active, err := db.QueryContext(ctx, "SELECT channel_id FROM lobby_active")
	if err != nil {
		return nil, err
	}
	defer active.Close()
	for active.Next() {
		var channel snowflake.ID
		if err = active.Scan(&channel); err != nil {
			return nil, err
		}
		s.active[channel] = true
	}
	if err = active.Err(); err != nil {
		return nil, err
	}
	active.Close()
	controls, err := db.QueryContext(ctx, "SELECT channel_id,guild_id,owner_id,locked,snapshot FROM lobby_control_state")
	if err != nil {
		return nil, err
	}
	defer controls.Close()
	for controls.Next() {
		v := &lobbyControls{db: db}
		var snapshot string
		if err = controls.Scan(&v.channel, &v.guild, &v.owner, &v.locked, &snapshot); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(snapshot), &v.saved); err != nil {
			return nil, err
		}
		if s.active[v.channel] {
			s.controls[v.channel] = v
		}
	}
	return s, controls.Err()
}
func (s *lobbyStore) generator(guild snowflake.ID) snowflake.ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generators[guild]
}
func (s *lobbyStore) set(ctx context.Context, guild, channel snowflake.ID, name string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if channel == 0 {
		if s.generators[guild] == 0 {
			return ":x: No lobby generator is set for this server.", false, nil
		}
		if _, err := s.db.ExecContext(ctx, "DELETE FROM lobby_generator WHERE guild_id=?", guild.String()); err != nil {
			return "", false, err
		}
		delete(s.generators, guild)
		return ":white_check_mark: Lobby generator cleared.", true, nil
	}
	if _, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO lobby_generator (guild_id,channel_id) VALUES (?,?)", guild.String(), channel.String()); err != nil {
		return "", false, err
	}
	s.generators[guild] = channel
	return fmt.Sprintf(":white_check_mark: **%s** is now the lobby generator.", name), true, nil
}
func lobbyCommand() discord.SlashCommandCreate {
	permissions := discord.PermissionManageChannels
	return discord.SlashCommandCreate{Name: "lobby", Description: "Dynamic voice lobby tools.", DefaultMemberPermissions: omit.New(&permissions), Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionSubCommand{Name: "set", Description: "Set or clear the voice channel that creates dynamic lobbies.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionChannel{Name: "channel", Description: "The voice channel to use as a lobby generator. Leave empty to clear.", ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildVoice}}}}}}
}
func configureLobbySettings(ctx context.Context, guild func() snowflake.ID, store *lobbyStore) bot.ConfigOpt {
	return bot.WithEventListenerFunc(func(e *events.ApplicationCommandInteractionCreate) {
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if !ok || data.CommandName() != "lobby" || ctx.Err() != nil || e.GuildID() == nil || *e.GuildID() != guild() {
			return
		}
		go runLobbySettings(ctx, e, data, store)
	})
}
func runLobbySettings(ctx context.Context, e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, store *lobbyStore) {
	outcome := trackCommand(e)
	defer outcome.finish(false)
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if e.Member() == nil || !hasPermission(e.Member().Permissions, discord.PermissionManageChannels) {
		_ = e.CreateMessage(discord.MessageCreate{Content: ":x: You need Manage Channels permissions to configure the lobby generator.", Flags: discord.MessageFlagEphemeral}, rest.WithCtx(work))
		return
	}
	if e.DeferCreateMessage(true, rest.WithCtx(work)) != nil {
		return
	}
	id, _ := data.OptSnowflake("channel")
	name := ""
	text := ""
	success := false
	if id != 0 {
		value, err := e.Client().Rest.GetChannel(id, rest.WithCtx(work))
		target, ok := value.(discord.GuildVoiceChannel)
		if err != nil || !ok || target.GuildID() != *e.GuildID() {
			text = ":x: Could not configure the lobby generator. Please try again later."
		} else {
			name = target.Name()
		}
	}
	if text == "" {
		var err error
		text, success, err = store.set(work, *e.GuildID(), id, name)
		if err != nil {
			text = ":x: Could not save the lobby generator. Please try again later."
		}
	}
	_, err := e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &text, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(work))
	outcome.finish(success && err == nil)
}
