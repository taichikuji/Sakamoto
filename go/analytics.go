package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type analyticsStore struct {
	db     *sql.DB
	timer  *time.Timer
	mu     sync.Mutex
	closed bool
}

var activeAnalytics atomic.Pointer[analyticsStore]

func newAnalytics(db *sql.DB) (*analyticsStore, error) {
	s := &analyticsStore{db: db}
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS command_analytics (
day TEXT NOT NULL, command_name TEXT NOT NULL, success_count INTEGER NOT NULL DEFAULT 0,
failure_count INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (day,command_name))`)
	if err != nil {
		return nil, err
	}
	if err = s.prune(time.Now()); err != nil {
		return nil, err
	}
	s.schedulePrune()
	return s, nil
}

func (s *analyticsStore) schedulePrune() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	now := time.Now().UTC()
	next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	s.timer = time.AfterFunc(time.Until(next), func() {
		if err := s.prune(time.Now()); err != nil {
			slog.Warn("Could not prune aggregate command data")
		}
		s.schedulePrune()
	})
}
func (s *analyticsStore) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
}
func (s *analyticsStore) prune(now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := s.db.ExecContext(ctx, "DELETE FROM command_analytics WHERE day < ?", now.UTC().AddDate(0, 0, -89).Format(time.DateOnly))
	return err
}
func (s *analyticsStore) record(name string, succeeded bool, now time.Time) error {
	success, failure := 0, 1
	if succeeded {
		success, failure = 1, 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := s.db.ExecContext(ctx, `INSERT INTO command_analytics(day,command_name,success_count,failure_count) VALUES(?,?,?,?)
ON CONFLICT(day,command_name) DO UPDATE SET success_count=success_count+excluded.success_count,failure_count=failure_count+excluded.failure_count`, now.UTC().Format(time.DateOnly), name, success, failure)
	return err
}

type commandOutcome struct {
	once  sync.Once
	store *analyticsStore
	name  string
}

func trackCommand(e *events.ApplicationCommandInteractionCreate) *commandOutcome {
	data, ok := e.Data.(discord.SlashCommandInteractionData)
	if !ok || e.GuildID() == nil {
		return &commandOutcome{}
	}
	name := data.CommandName()
	if data.SubCommandGroupName != nil {
		name += " " + *data.SubCommandGroupName
	}
	if data.SubCommandName != nil {
		name += " " + *data.SubCommandName
	}
	return &commandOutcome{store: activeAnalytics.Load(), name: name}
}
func (o *commandOutcome) finish(success bool) {
	if o == nil {
		return
	}
	o.once.Do(func() {
		if o.store != nil {
			if err := o.store.record(o.name, success, time.Now()); err != nil {
				slog.Warn("Could not record aggregate command outcome")
			}
		}
	})
}

type commandStats struct {
	Name             string
	Success, Failure int
}

func (s *analyticsStore) stats(ctx context.Context, days int, now time.Time) ([]commandStats, error) {
	if days < 1 || days > 90 {
		return nil, fmt.Errorf("days must be between 1 and 90")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT command_name,SUM(success_count),SUM(failure_count) FROM command_analytics WHERE day>=? GROUP BY command_name", now.UTC().AddDate(0, 0, -days+1).Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []commandStats
	for rows.Next() {
		var row commandStats
		if err = rows.Scan(&row.Name, &row.Success, &row.Failure); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
func failureRate(row commandStats) float64 {
	if row.Success+row.Failure == 0 {
		return 0
	}
	return float64(row.Failure) / float64(row.Success+row.Failure)
}
func statsRow(row commandStats) string {
	return fmt.Sprintf("`/%s` — %d uses; %d/%d fail/success (%.1f%% failed)", row.Name, row.Success+row.Failure, row.Failure, row.Success, 100*failureRate(row))
}
func limitedStats(lines []string, empty string, limit int) string {
	if len(lines) == 0 {
		return empty
	}
	if len(lines) > limit {
		left := len(lines) - limit
		lines = append(lines[:limit], fmt.Sprintf("*…and %d more.*", left))
	}
	return strings.Join(lines, "\n")
}

func analyticsEmbed(rows []commandStats, days int, commands []discord.SlashCommandCreate) discord.Embed {
	used := make(map[string]bool)
	totals := commandStats{}
	most := append([]commandStats(nil), rows...)
	var failures []commandStats
	for _, row := range rows {
		used[row.Name] = true
		totals.Success += row.Success
		totals.Failure += row.Failure
		if row.Failure > 0 {
			failures = append(failures, row)
		}
	}
	sort.Slice(most, func(i, j int) bool {
		a, b := most[i], most[j]
		if a.Success+a.Failure == b.Success+b.Failure {
			return a.Name > b.Name
		}
		return a.Success+a.Failure > b.Success+b.Failure
	})
	sort.Slice(failures, func(i, j int) bool {
		a, b := failures[i], failures[j]
		if failureRate(a) != failureRate(b) {
			return failureRate(a) > failureRate(b)
		}
		if a.Failure != b.Failure {
			return a.Failure > b.Failure
		}
		return a.Name > b.Name
	})
	var mostLines, failureLines, unused []string
	for _, row := range most {
		mostLines = append(mostLines, statsRow(row))
	}
	for _, row := range failures {
		failureLines = append(failureLines, statsRow(row))
	}
	entries, _ := helpCatalog(commands)
	for _, entry := range walkHelp(entries, "") {
		if len(entry.Options) > 0 && entry.Options[0].Type <= 2 {
			continue
		}
		if !used[entry.Name] {
			unused = append(unused, entry.Name)
		}
	}
	sort.Strings(unused)
	for i, name := range unused {
		unused[i] = "`/" + name + "`"
	}
	inline := false
	return discord.Embed{Type: discord.EmbedTypeRich, Title: fmt.Sprintf("Command Analytics — Last %d Days", days), Description: "Aggregate guild usage only. Daily data is permanently deleted after 90 days.", Color: 0xFF3351, Fields: []discord.EmbedField{
		{Name: "Overview", Value: fmt.Sprintf("Attempts: **%d**\nSucceeded: **%d**\nFailed: **%d**\nFailure rate: **%.1f%%**", totals.Success+totals.Failure, totals.Success, totals.Failure, 100*failureRate(totals)), Inline: &inline},
		{Name: "Most Used", Value: limitedStats(mostLines, "No command usage recorded.", 5), Inline: &inline},
		{Name: "Highest Failure Rates", Value: limitedStats(failureLines, "No command failures recorded.", 5), Inline: &inline},
		{Name: "Unused", Value: limitedStats(unused, "Every current command was used.", 10), Inline: &inline},
	}}
}

func analyticsCommand() discord.SlashCommandCreate {
	minimum, maximum := 1, 90
	return discord.SlashCommandCreate{Name: "analytics", Description: "Shows aggregate command usage (Bot Owner Only).", Contexts: []discord.InteractionContextType{discord.InteractionContextTypeGuild}, Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionInt{Name: "days", Description: "Number of UTC days to report, from 1 to 90.", MinValue: &minimum, MaxValue: &maximum}}}
}
func configureAnalytics(ctx context.Context, guild func() snowflake.ID, commands func() []discord.SlashCommandCreate, owners *applicationOwners, store *analyticsStore) bot.ConfigOpt {
	return bot.WithEventListenerFunc(func(e *events.ApplicationCommandInteractionCreate) {
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if !ok || data.CommandName() != "analytics" || e.GuildID() == nil || *e.GuildID() != guild() {
			return
		}
		outcome := trackCommand(e)
		go func() {
			defer outcome.finish(false)
			work, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if e.DeferCreateMessage(true, rest.WithCtx(work)) != nil {
				return
			}
			allowed, err := owners.allowed(work, e.Client().Rest, e.User().ID)
			message := ":x: Only the bot owner can view command analytics."
			if err != nil {
				message = ":x: Could not verify the bot owner. Try again later."
			} else if allowed {
				days, present := data.OptInt("days")
				if !present {
					days = 30
				}
				rows, err := store.stats(work, days, time.Now())
				if err == nil {
					embeds := []discord.Embed{analyticsEmbed(rows, days, commands())}
					_, err = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Embeds: &embeds}, rest.WithCtx(work))
					outcome.finish(err == nil)
					return
				}
				message = ":x: Could not load command analytics."
			}
			_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message}, rest.WithCtx(work))
		}()
	})
}
