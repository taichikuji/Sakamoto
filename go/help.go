package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type helpEntry struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Type        int         `json:"type"`
	Required    bool        `json:"required"`
	Options     []helpEntry `json:"options"`
}

func helpCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{Name: "help", Description: "Shows a list of available commands or details about a specific command.", Options: []discord.ApplicationCommandOption{
		discord.ApplicationCommandOptionString{Name: "command_name", Description: "Command or subcommand to describe, such as play.", Autocomplete: true},
	}}
}

func helpCatalog(commands []discord.SlashCommandCreate) ([]helpEntry, error) {
	b, err := json.Marshal(commands)
	if err != nil {
		return nil, err
	}
	var result []helpEntry
	err = json.Unmarshal(b, &result)
	return result, err
}

func normalizeCommand(name string) string {
	return strings.Join(strings.Fields(strings.TrimPrefix(strings.TrimSpace(strings.ToLower(name)), "/")), " ")
}

func helpUsage(entry helpEntry) string {
	usage := "/" + entry.Name
	for _, option := range entry.Options {
		if option.Type <= 2 {
			continue
		}
		if option.Required {
			usage += " <" + option.Name + ">"
		} else {
			usage += " [" + option.Name + "]"
		}
	}
	return usage
}

func walkHelp(entries []helpEntry, prefix string) []helpEntry {
	var result []helpEntry
	for _, entry := range entries {
		entry.Name = strings.TrimSpace(prefix + " " + entry.Name)
		result = append(result, entry)
		for _, option := range entry.Options {
			if option.Type <= 2 {
				result = append(result, walkHelp([]helpEntry{option}, entry.Name)...)
			}
		}
	}
	return result
}

func helpSubcommands(entry helpEntry) string {
	var lines []string
	for _, child := range walkHelp([]helpEntry{entry}, "")[1:] {
		if len(child.Options) > 0 && child.Options[0].Type <= 2 {
			continue
		}
		lines = append(lines, "`"+helpUsage(child)+"` — "+child.Description)
	}
	return strings.Join(lines, "\n")
}

func helpDetail(entry helpEntry) discord.Embed {
	embed := discord.Embed{Title: "Help: /" + entry.Name, Description: entry.Description, Color: 0xFF3351}
	if len(entry.Options) > 0 && entry.Options[0].Type <= 2 {
		embed.Fields = []discord.EmbedField{{Name: "Subcommands", Value: helpSubcommands(entry)}}
		return embed
	}
	embed.Fields = []discord.EmbedField{{Name: "Usage", Value: "`" + helpUsage(entry) + "`"}}
	var details []string
	for _, option := range entry.Options {
		required := "optional"
		if option.Required {
			required = "required"
		}
		details = append(details, "`"+option.Name+"` ("+required+") — "+option.Description)
	}
	if len(details) > 0 {
		embed.Fields = append(embed.Fields, discord.EmbedField{Name: "Parameters", Value: strings.Join(details, "\n")})
	}
	return embed
}

func helpOverview(entries []helpEntry) []discord.Embed {
	pages := []discord.Embed{}
	for start := 0; start < len(entries) || start == 0; start += 5 {
		embed := discord.Embed{Title: "Help", Description: "Use `/help <command>` for usage and parameter details.", Color: 0xFF3351}
		for i := start; i < len(entries) && i < start+5; i++ {
			entry := entries[i]
			value := entry.Description
			if len(entry.Options) > 0 && entry.Options[0].Type <= 2 {
				value += "\n" + helpSubcommands(entry)
			} else if usage := helpUsage(entry); usage != "/"+entry.Name {
				value += "\nUsage: `" + usage + "`"
			}
			embed.Fields = append(embed.Fields, discord.EmbedField{Name: "/" + entry.Name, Value: value})
		}
		if len(entries) > 5 {
			embed.Footer = &discord.EmbedFooter{Text: fmt.Sprintf("Page %d of %d", start/5+1, (len(entries)+4)/5)}
		}
		pages = append(pages, embed)
	}
	return pages
}

type helpView struct {
	mu      sync.Mutex
	owner   snowflake.ID
	pages   []discord.Embed
	index   int
	expired bool
	timer   *time.Timer
}

func (v *helpView) components(key string) []discord.LayoutComponent {
	return []discord.LayoutComponent{discord.NewActionRow(
		discord.NewSecondaryButton("Previous", key+":prev").WithDisabled(v.expired || v.index == 0),
		discord.NewSecondaryButton("Next", key+":next").WithDisabled(v.expired || v.index == len(v.pages)-1),
	)}
}

func (v *helpView) turn(e *events.ComponentInteractionCreate, key string, step int) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if e.User().ID != v.owner {
		return e.CreateMessage(discord.MessageCreate{Content: "Run `/help` to open your own pages.", Flags: discord.MessageFlagEphemeral})
	}
	if v.expired {
		return e.CreateMessage(discord.MessageCreate{Content: "Run `/help` to open new pages.", Flags: discord.MessageFlagEphemeral})
	}
	v.index = max(0, min(len(v.pages)-1, v.index+step))
	embeds := []discord.Embed{v.pages[v.index]}
	components := v.components(key)
	return e.UpdateMessage(discord.MessageUpdate{Embeds: &embeds, Components: &components})
}

func configureHelp(ctx context.Context, guild func() snowflake.ID, commands func() []discord.SlashCommandCreate) []bot.ConfigOpt {
	var mu sync.Mutex
	views := make(map[string]*helpView)
	context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		for key, v := range views {
			v.timer.Stop()
			delete(views, key)
		}
	})
	inGuild := func(id *snowflake.ID) bool { return ctx.Err() == nil && id != nil && guild() != 0 && *id == guild() }
	return []bot.ConfigOpt{
		bot.WithEventListenerFunc(func(e *events.ApplicationCommandInteractionCreate) {
			data, ok := e.Data.(discord.SlashCommandInteractionData)
			if !ok || !inGuild(e.GuildID()) || data.CommandName() != "help" {
				return
			}
			catalog, err := helpCatalog(commands())
			outcome := trackCommand(e)
			defer outcome.finish(false)
			if err != nil {
				_ = e.CreateMessage(discord.MessageCreate{Content: "Could not read command metadata.", Flags: discord.MessageFlagEphemeral})
				return
			}
			name, present := data.OptString("command_name")
			if present {
				for _, entry := range walkHelp(catalog, "") {
					if entry.Name == normalizeCommand(name) {
						outcome.finish(e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{helpDetail(entry)}, Flags: discord.MessageFlagEphemeral}) == nil)
						return
					}
				}
				outcome.finish(e.CreateMessage(discord.MessageCreate{Content: fmt.Sprintf("Command `%s` not found.", strings.ReplaceAll(name, "`", "\\`")), Flags: discord.MessageFlagEphemeral, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}) == nil)
				return
			}
			pages := helpOverview(catalog)
			message := discord.MessageCreate{Embeds: pages[:1]}
			if len(pages) == 1 {
				outcome.finish(e.CreateMessage(message) == nil)
				return
			}
			key := "help:" + e.ID().String()
			view := &helpView{owner: e.User().ID, pages: pages}
			message.Components = view.components(key)
			mu.Lock()
			views[key] = view
			view.timer = time.AfterFunc(180*time.Second, func() {
				view.mu.Lock()
				defer view.mu.Unlock()
				view.expired = true
				components := view.components(key)
				mu.Lock()
				delete(views, key)
				mu.Unlock()
				update, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Components: &components}, rest.WithCtx(update))
			})
			mu.Unlock()
			err = e.CreateMessage(message)
			outcome.finish(err == nil)
			if err != nil {
				mu.Lock()
				view.timer.Stop()
				delete(views, key)
				mu.Unlock()
			}
		}),
		bot.WithEventListenerFunc(func(e *events.ComponentInteractionCreate) {
			if !inGuild(e.GuildID()) {
				return
			}
			id := e.Data.CustomID()
			parts := strings.Split(id, ":")
			if len(parts) != 3 || parts[0] != "help" {
				return
			}
			key := strings.Join(parts[:2], ":")
			mu.Lock()
			view := views[key]
			mu.Unlock()
			if view == nil {
				_ = e.CreateMessage(discord.MessageCreate{Content: "Run `/help` to open new pages.", Flags: discord.MessageFlagEphemeral})
				return
			}
			step := 1
			if parts[2] == "prev" {
				step = -1
			}
			_ = view.turn(e, key, step)
		}),
		bot.WithEventListenerFunc(func(e *events.AutocompleteInteractionCreate) {
			if !inGuild(e.GuildID()) || e.Data.CommandName != "help" {
				return
			}
			catalog, _ := helpCatalog(commands())
			query := normalizeCommand(e.Data.String("command_name"))
			choices := []discord.AutocompleteChoice{}
			for _, entry := range walkHelp(catalog, "") {
				if strings.Contains(entry.Name, query) {
					choices = append(choices, discord.AutocompleteChoiceString{Name: "/" + entry.Name, Value: entry.Name})
					if len(choices) == 25 {
						break
					}
				}
			}
			_ = e.AutocompleteResult(choices)
		}),
	}
}
