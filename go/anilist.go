package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

const aniWeekly = ":calendar_spiral: Browse this week's airing anime on [AniChart](https://anichart.net/airing), or use [MyAnimeList](https://myanimelist.net/anime/season/schedule)."
const aniOwnerError = ":x: Only the person who searched can change this result."

func anilistCommand() discord.SlashCommandCreate {
	command := discord.SlashCommandCreate{Name: "anilist", Description: "Search AniList's public catalogue."}
	for _, entry := range []struct{ name, description, query string }{
		{"anime", "Search AniList for an anime.", "Anime title to search for."},
		{"manga", "Search AniList for a manga.", "Manga title to search for."},
		{"character", "Search AniList for a character.", "Character name to search for."},
		{"user", "Search for an AniList user.", "AniList username to search for."},
	} {
		command.Options = append(command.Options, discord.ApplicationCommandOptionSubCommand{Name: entry.name, Description: entry.description, Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{Name: "query", Description: entry.query, Required: true, Autocomplete: true}}})
	}
	choices := func(values ...string) []discord.ApplicationCommandOptionChoiceString {
		result := make([]discord.ApplicationCommandOptionChoiceString, 0, len(values))
		for _, v := range values {
			result = append(result, discord.ApplicationCommandOptionChoiceString{Name: v, Value: v})
		}
		return result
	}
	formats := choices("TV", "TV_SHORT", "MOVIE", "SPECIAL", "OVA", "ONA", "MUSIC", "MANGA", "NOVEL", "ONE_SHOT")
	for i := range formats {
		formats[i].Name = aniLabel(formats[i].Value)
	}
	minimum, maximum := 1900, 2100
	command.Options = append(command.Options,
		discord.ApplicationCommandOptionSubCommand{Name: "top", Description: "Browse top-ranked anime or manga on AniList.", Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionString{Name: "media_type", Description: "The kind of media to rank (defaults to Anime).", Choices: []discord.ApplicationCommandOptionChoiceString{{Name: "Anime", Value: "ANIME"}, {Name: "Manga", Value: "MANGA"}}},
			discord.ApplicationCommandOptionInt{Name: "year", Description: "Only include titles from this year.", MinValue: &minimum, MaxValue: &maximum},
			discord.ApplicationCommandOptionString{Name: "genre", Description: "Only include titles in this genre.", Choices: choices("Action", "Adventure", "Comedy", "Drama", "Ecchi", "Fantasy", "Horror", "Mahou Shoujo", "Mecha", "Music", "Mystery", "Psychological", "Romance", "Sci-Fi", "Slice of Life", "Sports", "Supernatural", "Thriller")},
			discord.ApplicationCommandOptionString{Name: "season", Description: "Only include titles from this anime season.", Choices: []discord.ApplicationCommandOptionChoiceString{{Name: "Winter", Value: "WINTER"}, {Name: "Spring", Value: "SPRING"}, {Name: "Summer", Value: "SUMMER"}, {Name: "Fall", Value: "FALL"}}},
			discord.ApplicationCommandOptionString{Name: "format", Description: "Only include titles in this release format.", Choices: formats},
		}},
		discord.ApplicationCommandOptionSubCommand{Name: "weekly", Description: "Open this week's anime airing schedules."},
	)
	return command
}

func aniFailure(err error) string {
	var api *aniError
	if errors.As(err, &api) && api.status != 0 {
		if api.status == 429 {
			return ":x: AniList API is rate limiting requests. Please try again later."
		}
		return fmt.Sprintf(":x: AniList API returned HTTP %d. Please try again later.", api.status)
	}
	return ":x: Could not get a response from AniList. Please try again later."
}

func aniPages(results []aniResult, kind string, cached, rank bool) []discord.Embed {
	pages := make([]discord.Embed, 0, len(results))
	for i, result := range results {
		embed := aniEmbed(result, kind, cached)
		if len(results) > 1 || rank {
			label := "Page"
			if rank {
				label = "Rank"
			}
			embed.Footer.Text = cutRunes(fmt.Sprintf("%s %d/%d • %s", label, i+1, len(results), embed.Footer.Text), 2048)
		}
		pages = append(pages, embed)
	}
	return pages
}

func configureAniList(ctx context.Context, guild func() snowflake.ID, pager *messagePager) []bot.ConfigOpt {
	client := newAniList(integrationHTTP, "https://graphql.anilist.co")
	inGuild := func(id *snowflake.ID) bool { return ctx.Err() == nil && id != nil && guild() != 0 && *id == guild() }
	return []bot.ConfigOpt{
		bot.WithEventListenerFunc(func(e *events.ApplicationCommandInteractionCreate) {
			data, ok := e.Data.(discord.SlashCommandInteractionData)
			if !ok || !inGuild(e.GuildID()) || data.CommandName() != "anilist" || data.SubCommandName == nil {
				return
			}
			go runAniList(ctx, e, data, client, pager)
		}),
		bot.WithEventListenerFunc(func(e *events.AutocompleteInteractionCreate) {
			if !inGuild(e.GuildID()) || e.Data.CommandName != "anilist" || e.Data.SubCommandName == nil {
				return
			}
			kind := strings.ToUpper(*e.Data.SubCommandName)
			if kind != "ANIME" && kind != "MANGA" && kind != "CHARACTER" && kind != "USER" {
				return
			}
			go func() {
				work, cancel := context.WithTimeout(ctx, 2400*time.Millisecond)
				defer cancel()
				results, err := client.autocomplete(work, e.Data.String("query"), kind)
				choices := []discord.AutocompleteChoice{}
				if err == nil {
					for _, result := range results {
						choices = append(choices, discord.AutocompleteChoiceString{Name: result.name, Value: result.name})
					}
				}
				_ = e.AutocompleteResult(choices, rest.WithCtx(work))
			}()
		}),
	}
}

func runAniList(ctx context.Context, e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, client *anilistClient, pager *messagePager) {
	outcome := trackCommand(e)
	defer outcome.finish(false)
	work, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	private := func(text string) error {
		return e.CreateMessage(discord.MessageCreate{Content: text, Flags: discord.MessageFlagEphemeral, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(work))
	}
	sub := *data.SubCommandName
	if sub == "weekly" {
		outcome.finish(private(aniWeekly) == nil)
		return
	}
	kind := strings.ToUpper(sub)
	query, _ := data.OptString("query")
	query = strings.TrimSpace(query)
	if sub != "top" && query == "" {
		noun := "name"
		if sub == "anime" || sub == "manga" {
			noun = "title"
		}
		_ = private(fmt.Sprintf(":x: Enter a %s %s to search for.", sub, noun))
		return
	}
	// Python's public defer makes its later ephemeral errors public in Discord.
	// Keep this candidate private until the result is known; this difference is
	// explicitly unaccepted in MIGRATION.md pending review of the source bug.
	if e.DeferCreateMessage(true, rest.WithCtx(work)) != nil {
		return
	}
	var results []aniResult
	var cached bool
	var err error
	if sub == "top" {
		kind = "ANIME"
		if v, _ := data.OptString("media_type"); v == "MANGA" {
			kind = v
		}
		year, _ := data.OptInt("year")
		genre, _ := data.OptString("genre")
		season, _ := data.OptString("season")
		format, _ := data.OptString("format")
		results, cached, err = client.top(work, kind, year, genre, season, format)
	} else {
		results, cached, err = client.search(work, query, kind)
	}
	if err != nil || len(results) == 0 {
		text := aniFailure(err)
		if err == nil {
			if sub == "top" {
				text = fmt.Sprintf(":mag: No %s found with those filters.", strings.ToLower(kind))
			} else {
				text = fmt.Sprintf(":mag: No %s found for `%s`.", sub, query)
			}
		}
		_, _ = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &text, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(work))
		return
	}
	// Resolve the private defer before sending a genuinely public followup.
	placeholder := "\u200b"
	if _, err = e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &placeholder}, rest.WithCtx(work)); err != nil {
		return
	}
	defer func() {
		cleanup, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		_ = e.Client().Rest.DeleteInteractionResponse(e.ApplicationID(), e.Token(), rest.WithCtx(cleanup))
	}()
	var messageID snowflake.ID
	post := func(message discord.MessageCreate) error {
		sent, err := e.Client().Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), message, rest.WithCtx(work))
		if err == nil {
			messageID = sent.ID
		}
		return err
	}
	edit := func(update discord.MessageUpdate) error {
		editCtx, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		_, err := e.Client().Rest.UpdateFollowupMessage(e.ApplicationID(), e.Token(), messageID, update, rest.WithCtx(editCtx))
		return err
	}
	outcome.finish(pager.show(ctx, e, aniPages(results, kind, cached, sub == "top"), 5*time.Minute, aniOwnerError, post, edit) == nil)
}
