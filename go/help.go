package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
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
		discord.ApplicationCommandOptionString{Name: "command_name", Description: "Command or subcommand to describe, such as `play`.", Autocomplete: true},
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
	inline := false
	embed := discord.Embed{Type: discord.EmbedTypeRich, Title: "Help: /" + entry.Name, Description: entry.Description, Color: 0xFF3351}
	if len(entry.Options) > 0 && entry.Options[0].Type <= 2 {
		embed.Fields = []discord.EmbedField{{Name: "Subcommands", Value: helpSubcommands(entry), Inline: &inline}}
		return embed
	}
	embed.Fields = []discord.EmbedField{{Name: "Usage", Value: "`" + helpUsage(entry) + "`", Inline: &inline}}
	var details []string
	// Slash registration has no default-value field. These handler defaults
	// are still part of Python's help output and must remain visible.
	defaults := map[string]map[string]string{"clear": {"amount": "1"}, "analytics": {"days": "30"}, "anilist top": {"media_type": "ANIME"}}
	for _, option := range entry.Options {
		required := "optional"
		if option.Required {
			required = "required"
		}
		description := option.Description
		if value, ok := defaults[entry.Name][option.Name]; ok && !option.Required {
			description += " Default: `" + value + "`."
		}
		details = append(details, "`"+option.Name+"` ("+required+") — "+description)
	}
	if len(details) > 0 {
		embed.Fields = append(embed.Fields, discord.EmbedField{Name: "Parameters", Value: strings.Join(details, "\n"), Inline: &inline})
	}
	return embed
}

func helpOverview(entries []helpEntry) []discord.Embed {
	pages := []discord.Embed{}
	for start := 0; start < len(entries) || start == 0; start += 5 {
		inline := false
		embed := discord.Embed{Type: discord.EmbedTypeRich, Title: "Help", Description: "Use `/help <command>` for usage and parameter details.", Color: 0xFF3351}
		for i := start; i < len(entries) && i < start+5; i++ {
			entry := entries[i]
			value := entry.Description
			if len(entry.Options) > 0 && entry.Options[0].Type <= 2 {
				value += "\n" + helpSubcommands(entry)
			} else if usage := helpUsage(entry); usage != "/"+entry.Name {
				value += "\nUsage: `" + usage + "`"
			}
			embed.Fields = append(embed.Fields, discord.EmbedField{Name: "/" + entry.Name, Value: value, Inline: &inline})
		}
		if len(entries) > 5 {
			embed.Footer = &discord.EmbedFooter{Text: fmt.Sprintf("Page %d of %d", start/5+1, (len(entries)+4)/5)}
		}
		pages = append(pages, embed)
	}
	return pages
}

func configureHelp(ctx context.Context, guild func() snowflake.ID, commands func() []discord.SlashCommandCreate, pager *messagePager) []bot.ConfigOpt {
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
				outcome.finish(e.CreateMessage(discord.MessageCreate{Content: fmt.Sprintf("Command `%s` not found.", name), Flags: discord.MessageFlagEphemeral, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}) == nil)
				return
			}
			pages := helpOverview(catalog)
			outcome.finish(pager.show(ctx, e, pages, 180*time.Second, "", func(message discord.MessageCreate) error { return e.CreateMessage(message) }, nil) == nil)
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
