package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
)

type honeypot struct {
	mu             sync.Mutex
	db             *sql.DB
	channels, logs map[snowflake.ID]snowflake.ID
	inflight       map[[2]snowflake.ID]bool
	workers        sync.WaitGroup
	closed         bool
}

func newHoneypot(ctx context.Context, db *sql.DB) (*honeypot, error) {
	if db == nil {
		return nil, errors.New("honeypot database unavailable")
	}
	h := &honeypot{db: db, channels: make(map[snowflake.ID]snowflake.ID), logs: make(map[snowflake.ID]snowflake.ID), inflight: make(map[[2]snowflake.ID]bool)}
	for _, table := range []struct {
		name   string
		values map[snowflake.ID]snowflake.ID
	}{{"honeypot_channels", h.channels}, {"honeypot_log_channels", h.logs}} {
		if _, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+table.name+" (guild_id INTEGER PRIMARY KEY,channel_id INTEGER NOT NULL)"); err != nil {
			return nil, err
		}
		rows, err := db.QueryContext(ctx, "SELECT guild_id,channel_id FROM "+table.name)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var guild, channel snowflake.ID
			if err = rows.Scan(&guild, &channel); err != nil {
				rows.Close()
				return nil, err
			}
			table.values[guild] = channel
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return h, nil
}
func (h *honeypot) settings(guild snowflake.ID) (snowflake.ID, snowflake.ID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.channels[guild], h.logs[guild]
}
func (h *honeypot) set(ctx context.Context, guild, channel snowflake.ID, log bool) (string, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	values, other, table := h.channels, h.logs, "honeypot_channels"
	if log {
		values, other, table = h.logs, h.channels, "honeypot_log_channels"
	}
	if channel != 0 && other[guild] == channel {
		return ":x: The honeypot and log channels must be different.", false, nil
	}
	var err error
	if channel == 0 {
		_, err = h.db.ExecContext(ctx, "DELETE FROM "+table+" WHERE guild_id=?", guild.String())
	} else {
		_, err = h.db.ExecContext(ctx, "INSERT OR REPLACE INTO "+table+" (guild_id,channel_id) VALUES (?,?)", guild.String(), channel.String())
	}
	if err != nil {
		return "", false, err
	}
	if channel == 0 {
		delete(values, guild)
		if log {
			return ":white_check_mark: Honeypot logging cleared.", true, nil
		}
		return ":white_check_mark: Honeypot cleared.", true, nil
	}
	values[guild] = channel
	if log {
		return fmt.Sprintf(":white_check_mark: Honeypot logs set to <#%s>.", channel), true, nil
	}
	return fmt.Sprintf(":white_check_mark: <#%s> is the honeypot. Messages from human members other than the server owner trigger a softban and recent-message cleanup.", channel), true, nil
}
func (h *honeypot) begin(ctx context.Context, guild, user snowflake.ID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := [2]snowflake.ID{guild, user}
	if h.closed || ctx.Err() != nil || h.inflight[key] {
		return false
	}
	h.inflight[key] = true
	h.workers.Add(1)
	return true
}
func (h *honeypot) end(guild, user snowflake.ID) {
	h.mu.Lock()
	delete(h.inflight, [2]snowflake.ID{guild, user})
	h.mu.Unlock()
	h.workers.Done()
}
func (h *honeypot) close() { h.mu.Lock(); h.closed = true; h.mu.Unlock(); h.workers.Wait() }

func honeypotCommand() discord.SlashCommandCreate {
	permissions := discord.PermissionAdministrator
	return discord.SlashCommandCreate{Name: "honeypot", Description: "Configure a channel that catches server-wide spam.", DefaultMemberPermissions: omit.New(&permissions), Options: []discord.ApplicationCommandOption{
		discord.ApplicationCommandOptionSubCommandGroup{Name: "log", Description: "Configure honeypot logs.", Options: []discord.ApplicationCommandOptionSubCommand{{Name: "set", Description: "Set or clear the honeypot log channel.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionChannel{Name: "channel", Description: "Staff log channel. Leave empty to clear it.", ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews}}}}}},
		discord.ApplicationCommandOptionSubCommand{Name: "set", Description: "Set or clear the spam honeypot channel.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionChannel{Name: "channel", Description: "Channel to use. Leave empty to clear the honeypot.", ChannelTypes: []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews}}}},
	}}
}
func honeypotPermissionError(log bool, botGuild, botChannel, everyone discord.Permissions) string {
	if log {
		if !hasPermission(botChannel, discord.PermissionViewChannel|discord.PermissionSendMessages) {
			return ":x: Sakamoto needs View Channel and Send Messages in the log channel."
		}
		return ""
	}
	if !hasPermission(botGuild, discord.PermissionBanMembers) {
		return ":x: Sakamoto needs the Ban Members permission."
	}
	if !hasPermission(botChannel, discord.PermissionViewChannel) {
		return ":x: Sakamoto needs View Channel permission."
	}
	if !hasPermission(everyone, discord.PermissionSendMessages|discord.PermissionAttachFiles) {
		return ":x: Everyone needs Send Messages and Attach Files permissions."
	}
	return ""
}

// Reuse SDK overwrites with fresh REST metadata; no permanent member/role cache.
func honeypotPermissions(ctx context.Context, api rest.Rest, guild, botID snowflake.ID, channel discord.GuildChannel) (discord.Permissions, discord.Permissions, discord.Permissions, error) {
	g, err := api.GetGuild(guild, false, rest.WithCtx(ctx))
	if err != nil {
		return 0, 0, 0, err
	}
	member, err := api.GetMember(guild, botID, rest.WithCtx(ctx))
	if err != nil {
		return 0, 0, 0, err
	}
	caches := cache.New(cache.WithCaches(cache.FlagGuilds, cache.FlagRoles))
	caches.AddGuild(discord.CacheGuild{ID: guild, OwnerID: g.OwnerID})
	for _, role := range g.Roles {
		role.GuildID = guild
		caches.AddRole(role)
	}
	member.GuildID = guild
	permissions := caches.MemberPermissions(*member)
	inChannel := caches.MemberPermissionsInChannel(channel, *member)
	everyone := caches.MemberPermissionsInChannel(channel, discord.Member{GuildID: guild})
	if !hasPermission(inChannel, discord.PermissionViewChannel) {
		inChannel = 0
	}
	if !hasPermission(everyone, discord.PermissionViewChannel) {
		everyone = 0
	}
	return permissions, inChannel, everyone, nil
}

type honeypotAPI interface {
	AddBan(snowflake.ID, snowflake.ID, time.Duration, ...rest.RequestOpt) error
	DeleteBan(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error
	DeleteMessage(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error
	CreateMessage(snowflake.ID, discord.MessageCreate, ...rest.RequestOpt) (*discord.Message, error)
}

// All destructive actions stay simulated in the migration harness, even when
// configured by a real Discord command. Do not remove this without deployment approval.
type simulatedHoneypot struct{ honeypotAPI }

func (simulatedHoneypot) AddBan(snowflake.ID, snowflake.ID, time.Duration, ...rest.RequestOpt) error {
	slog.Info("Simulated honeypot ban; no member changed")
	return nil
}
func (simulatedHoneypot) DeleteBan(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error { return nil }
func (simulatedHoneypot) DeleteMessage(snowflake.ID, snowflake.ID, ...rest.RequestOpt) error {
	return nil
}

func discordFailure(err error) (int, rest.JSONErrorCode, string) {
	var api *rest.Error
	if errors.As(err, &api) {
		status := 0
		if api.Response != nil {
			status = api.Response.StatusCode
		}
		reason := cutRunes(strings.ReplaceAll(api.Message, "\n", " "), 120)
		if reason == "" {
			reason = "no details"
		}
		return status, api.Code, reason
	}
	return 0, 0, "no details"
}

type banChecks struct{ known, canBan, above bool }

func honeypotBanFailure(err error, checks banChecks) string {
	status, code, reason := discordFailure(err)
	if status == 0 {
		return "Ban status unknown: Discord connection failed; check whether the member is banned. Recent messages may remain."
	}
	detail := "Discord rejected the ban: " + reason
	switch {
	case status == 403:
		detail = "Discord denied the ban: " + reason
		if code == 50013 && checks.known {
			if !checks.canBan {
				detail = "Sakamoto lacks Ban Members permission"
			} else if !checks.above {
				detail = "Sakamoto's role is not above the member's"
			}
		}
	case status == 404:
		detail = "Discord could not find the requested resource: " + reason
	case status >= 500:
		detail = "Discord server error: " + reason
	}
	if status >= 500 {
		return "Ban status unknown: " + detail + "; check whether the member is banned. Recent messages may remain."
	}
	return "Ban failed: " + detail + ". Recent messages may remain."
}
func honeypotUnbanFailure(err error) string {
	status, _, reason := discordFailure(err)
	if status == 0 {
		return "Unban status unknown: Discord connection failed; check whether the member is banned."
	}
	if status >= 500 {
		return "Unban status unknown: Discord server error: " + reason + "; check whether the member is banned."
	}
	detail := "failed"
	if status == 403 {
		detail = "denied"
	}
	return "Unban " + detail + ": " + reason + "; manual unban required."
}
func runHoneypotActions(ctx context.Context, api honeypotAPI, guild, channel, message, user snowflake.ID, checks func() banChecks) string {
	outcome := "Softbanned; recent messages removed."
	if err := api.AddBan(guild, user, time.Hour, rest.WithCtx(ctx), rest.WithReason(fmt.Sprintf("Posted in spam honeypot channel %s", channel))); err != nil {
		outcome = honeypotBanFailure(err, checks())
	} else {
		// A cancelled listener must still attempt its compensating unban.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := api.DeleteBan(guild, user, rest.WithCtx(cleanup), rest.WithReason(fmt.Sprintf("Completed honeypot softban in channel %s", channel)))
		cancel()
		if status, _, _ := discordFailure(err); err != nil && status != 404 {
			outcome = honeypotUnbanFailure(err)
		}
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := api.DeleteMessage(channel, message, rest.WithCtx(cleanup)); err != nil {
		if status, _, _ := discordFailure(err); status != 404 {
			outcome += " Triggering message could not be deleted."
		}
	}
	return outcome
}

func honeypotBanChecks(ctx context.Context, api rest.Rest, guild, botID snowflake.ID, targetRoles []snowflake.ID) banChecks {
	g, err := api.GetGuild(guild, false, rest.WithCtx(ctx))
	if err != nil {
		return banChecks{}
	}
	bot, err := api.GetMember(guild, botID, rest.WithCtx(ctx))
	if err != nil {
		return banChecks{}
	}
	return honeypotRoleChecks(g, *bot, targetRoles)
}
func honeypotRoleChecks(g *discord.RestGuild, bot discord.Member, targetRoles []snowflake.ID) banChecks {
	permissions := discord.Permissions(0)
	botTop, targetTop := discord.Role{ID: g.ID}, discord.Role{ID: g.ID}
	above := func(a, b discord.Role) bool {
		if a.ID == g.ID {
			return false
		}
		if b.ID == g.ID {
			return true
		}
		return a.Position > b.Position || a.Position == b.Position && a.ID < b.ID
	}
	for _, role := range g.Roles {
		if role.ID == g.ID || slices.Contains(bot.RoleIDs, role.ID) {
			permissions |= role.Permissions
			if above(role, botTop) {
				botTop = role
			}
		}
		if slices.Contains(targetRoles, role.ID) && above(role, targetTop) {
			targetTop = role
		}
	}
	return banChecks{known: true, canBan: bot.User.ID == g.OwnerID || hasPermission(permissions, discord.PermissionBanMembers), above: above(botTop, targetTop)}
}

func honeypotTrigger(message discord.Message, owner, channel snowflake.ID) bool {
	return channel != 0 && message.ChannelID == channel && message.Member != nil && !message.Author.Bot && message.Author.ID != owner && (message.Type == discord.MessageTypeDefault || message.Type == discord.MessageTypeReply)
}

func configureHoneypot(ctx context.Context, guild func() snowflake.ID, h *honeypot) []bot.ConfigOpt {
	return []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuildMessages)),
		bot.WithEventListenerFunc(func(e *events.ApplicationCommandInteractionCreate) {
			data, ok := e.Data.(discord.SlashCommandInteractionData)
			if !ok || data.CommandName() != "honeypot" || ctx.Err() != nil || e.GuildID() == nil || *e.GuildID() != guild() {
				return
			}
			go configureHoneypotChannel(ctx, e, data, h)
		}),
		bot.WithEventListenerFunc(func(e *events.MessageCreate) {
			if ctx.Err() != nil || e.GuildID == nil || *e.GuildID != guild() {
				return
			}
			channel, log := h.settings(*e.GuildID)
			if channel == 0 || channel != e.ChannelID {
				return
			}
			g, ok := e.Client().Caches.Guild(*e.GuildID)
			if !ok || g.OwnerID == 0 || !honeypotTrigger(e.Message, g.OwnerID, channel) {
				return
			}
			if !h.begin(ctx, *e.GuildID, e.Message.Author.ID) {
				return
			}
			go func() {
				defer h.end(*e.GuildID, e.Message.Author.ID)
				work, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				api := simulatedHoneypot{e.Client().Rest}
				outcome := runHoneypotActions(work, api, *e.GuildID, channel, e.Message.ID, e.Message.Author.ID, func() banChecks {
					return honeypotBanChecks(work, e.Client().Rest, *e.GuildID, e.Client().ID(), e.Message.Member.RoleIDs)
				})
				_, log = h.settings(*e.GuildID)
				if log != 0 {
					value, err := e.Client().Rest.GetChannel(log, rest.WithCtx(work))
					target, ok := value.(discord.GuildChannel)
					if err != nil || !ok || target.GuildID() != *e.GuildID || (target.Type() != discord.ChannelTypeGuildText && target.Type() != discord.ChannelTypeGuildNews) {
						slog.Warn("Honeypot log channel is unavailable in the test guild")
						return
					}
					_, err = api.CreateMessage(log, discord.MessageCreate{Content: fmt.Sprintf("🍯 Honeypot: <@%s> (`%s`) — SIMULATION: %s", e.Message.Author.ID, e.Message.Author.ID, outcome), AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(work))
					if err != nil && ctx.Err() == nil {
						slog.Warn("Could not post simulated honeypot result")
					}
				}
			}()
		}),
	}
}
func configureHoneypotChannel(ctx context.Context, e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, h *honeypot) {
	outcome := trackCommand(e)
	defer outcome.finish(false)
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	private := func(text string) {
		_ = e.CreateMessage(discord.MessageCreate{Content: text, Flags: discord.MessageFlagEphemeral}, rest.WithCtx(work))
	}
	if e.Member() == nil || !e.Member().Permissions.Has(discord.PermissionAdministrator) {
		private("You need Administrator to use this command.")
		return
	}
	if e.DeferCreateMessage(true, rest.WithCtx(work)) != nil {
		return
	}
	log := data.SubCommandGroupName != nil && *data.SubCommandGroupName == "log"
	channel, _ := data.OptSnowflake("channel")
	text := ""
	success := false
	if channel != 0 {
		other, logs := h.settings(*e.GuildID())
		if !log {
			other = logs
		}
		if channel == other {
			text = ":x: The honeypot and log channels must be different."
		} else {
			value, err := e.Client().Rest.GetChannel(channel, rest.WithCtx(work))
			target, ok := value.(discord.GuildChannel)
			if err != nil || !ok || target.GuildID() != *e.GuildID() || (target.Type() != discord.ChannelTypeGuildText && target.Type() != discord.ChannelTypeGuildNews) {
				text = ":x: Could not verify channel permissions. Please try again later."
			} else {
				guildPerms, channelPerms, everyone, err := honeypotPermissions(work, e.Client().Rest, *e.GuildID(), e.Client().ID(), target)
				if err != nil {
					text = ":x: Could not verify channel permissions. Please try again later."
				} else {
					text = honeypotPermissionError(log, guildPerms, channelPerms, everyone)
				}
			}
		}
	}
	if text == "" {
		var err error
		text, success, err = h.set(work, *e.GuildID(), channel, log)
		if err != nil {
			text = ":x: Could not save honeypot settings. Please try again later."
		}
	}
	_, err := e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &text, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(work))
	outcome.finish(success && err == nil)
}
