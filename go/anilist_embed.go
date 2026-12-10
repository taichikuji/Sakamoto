package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/disgoorg/disgo/discord"
	xhtml "golang.org/x/net/html"
)

func cutRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}
func cutDescriptionWord(text string, limit int) string {
	short := strings.TrimRightFunc(cutRunes(text, limit), unicode.IsSpace)
	if at := strings.LastIndexAny(short, " \n"); at > 0 {
		return strings.TrimRightFunc(short[:at], unicode.IsSpace)
	}
	return short
}
func cleanAniDescription(value any, fallback string) string {
	text, _ := value.(string)
	if text == "" {
		text = fallback
	}
	z := xhtml.NewTokenizer(strings.NewReader(text))
	parts := []string{}
	for {
		token := z.Next()
		if token == xhtml.ErrorToken {
			break
		}
		switch token {
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			name, _ := z.TagName()
			if string(name) == "br" {
				parts = append(parts, "\n")
			}
		case xhtml.TextToken:
			data := string(z.Text())
			if len(parts) > 0 && strings.HasSuffix(parts[len(parts)-1], "\n") && strings.HasPrefix(data, "\n") {
				data = data[1:]
			}
			parts = append(parts, data)
		}
	}
	text = strings.TrimSpace(strings.Join(parts, ""))
	if text == "" {
		text = fallback
	}
	for strings.Contains(text, "\n\n\n") {
		text = strings.ReplaceAll(text, "\n\n\n", "\n\n")
	}
	text = strings.NewReplacer("~!", "||", "!~", "||").Replace(text)
	if len([]rune(text)) <= 350 {
		return text
	}
	short := cutDescriptionWord(text, 349)
	close := ""
	if strings.Count(short, "||")%2 != 0 {
		short = cutDescriptionWord(text, 347)
		if strings.Count(short, "||")%2 != 0 {
			close = "||"
		}
	}
	return short + "…" + close
}
func aniString(value any, fallback string) string {
	if value == nil {
		return fallback
	}
	switch v := value.(type) {
	case string:
		if v != "" {
			return v
		}
	case json.Number:
		if v != "0" {
			return string(v)
		}
	case int:
		if v != 0 {
			return strconv.Itoa(v)
		}
	}
	return fallback
}
func aniInt(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case int:
		return int64(v), true
	}
	return 0, false
}
func aniLabel(value any) string {
	text := aniString(value, "")
	if text == "" {
		return "—"
	}
	words := strings.Split(text, "_")
	for i, word := range words {
		if word == "TV" || word == "OVA" || word == "ONA" {
			continue
		}
		runes := []rune(strings.ToLower(word))
		if len(runes) > 0 {
			runes[0] = unicode.ToTitle(runes[0])
		}
		words[i] = string(runes)
	}
	return strings.Join(words, " ")
}
func groupedInteger(value int64) string {
	text := strconv.FormatInt(value, 10)
	sign := ""
	if strings.HasPrefix(text, "-") {
		sign = "-"
		text = text[1:]
	}
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return sign + text
}
func aniCount(value any) string {
	if n, ok := aniInt(value); ok {
		return groupedInteger(n)
	}
	return "—"
}
func aniMap(value any) map[string]any { m, _ := value.(map[string]any); return m }
func aniURL(value any) string         { s, _ := value.(string); return s }

func aniEmbed(result aniResult, kind string, cached bool) discord.Embed {
	inline := true
	embed := discord.Embed{Type: discord.EmbedTypeRich, Color: 0xFF3351, URL: aniURL(result["siteUrl"])}
	name := "AniList"
	if cached {
		name += " • Cache Hit"
	}
	embed.Author = &discord.EmbedAuthor{Name: name, URL: "https://anilist.co/"}
	add := func(name, value string) {
		embed.Fields = append(embed.Fields, discord.EmbedField{Name: name, Value: value, Inline: &inline})
	}
	setImages := func(thumbnail, banner any) {
		if url := aniURL(thumbnail); url != "" {
			embed.Thumbnail = &discord.EmbedResource{URL: url}
		}
		if url := aniURL(banner); url != "" {
			embed.Image = &discord.EmbedResource{URL: url}
		}
	}
	if kind == "USER" {
		embed.Title = cutRunes(aniString(result["name"], "Unknown user"), 256)
		embed.Description = cleanAniDescription(result["about"], "No profile bio available.")
		stats := aniMap(result["statistics"])
		for _, category := range []struct{ key, label, progress, unit string }{{"anime", ":tv: Anime", "episodesWatched", "episodes"}, {"manga", ":books: Manga", "chaptersRead", "chapters"}} {
			values := aniMap(stats[category.key])
			add(category.label, aniCount(values["count"])+" entries\n"+aniCount(values[category.progress])+" "+category.unit)
		}
		joined := "—"
		if n, ok := aniInt(result["createdAt"]); ok {
			joined = fmt.Sprintf("<t:%d:D>", n)
		}
		add(":date: Joined", joined)
		embed.Footer = &discord.EmbedFooter{Text: "AniList user profile"}
		setImages(aniMap(result["avatar"])["large"], result["bannerImage"])
		return embed
	}
	if kind == "CHARACTER" {
		names := aniMap(result["name"])
		title := aniString(names["full"], aniString(names["native"], "Unknown character"))
		embed.Title = cutRunes(title, 256)
		embed.Description = cleanAniDescription(result["description"], "No synopsis available.")
		add(":transgender_symbol: Gender", aniString(result["gender"], "—"))
		add(":birthday: Age", aniString(result["age"], "—"))
		add(":heart: Favourites", aniCount(result["favourites"]))
		footer := "Character"
		if native, ok := names["native"].(string); ok && native != title {
			footer += " • " + native
		}
		embed.Footer = &discord.EmbedFooter{Text: cutRunes(footer, 2048)}
		setImages(aniMap(result["image"])["large"], nil)
		return embed
	}
	titles := aniMap(result["title"])
	embed.Title = cutRunes(aniString(titles["romaji"], aniString(titles["english"], aniString(titles["native"], "Unknown "+strings.ToLower(kind)))), 256)
	embed.Description = cleanAniDescription(result["description"], "No synopsis available.")
	score := "—"
	if n, ok := aniInt(result["averageScore"]); ok {
		score = fmt.Sprintf("%d/100", n)
	}
	add(":star: Score", score)
	if kind == "ANIME" {
		add(":clapper: Episodes", aniString(result["episodes"], "—"))
	} else {
		add(":books: Ch / Vol", aniString(result["chapters"], "—")+" / "+aniString(result["volumes"], "—"))
	}
	add(":satellite: Status", aniLabel(result["status"]))
	footer := aniLabel(result["format"])
	if genres, ok := result["genres"].([]any); ok {
		for _, genre := range genres {
			footer += " • " + fmt.Sprint(genre)
		}
	}
	embed.Footer = &discord.EmbedFooter{Text: cutRunes(footer, 2048)}
	setImages(aniMap(result["coverImage"])["large"], result["bannerImage"])
	return embed
}
