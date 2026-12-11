package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type steamClient struct {
	db           *sql.DB
	http         *http.Client
	baseURL, key string
}
type steamError struct {
	status int
	kind   string
}

func (e *steamError) Error() string { return "Steam request failed" } // Never include a URL containing the API key.

func developmentSteamKey() string {
	if key := strings.TrimSpace(os.Getenv("SAKAMOTO_GO_STEAM_TOKEN")); key != "" {
		return key
	}
	key, err := os.ReadFile("/run/secrets/dev_steam_token")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(key))
}
func newSteam(ctx context.Context, db *sql.DB, key string) (*steamClient, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("development Steam key is not configured")
	}
	if db == nil {
		return nil, errors.New("Steam database unavailable")
	}
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS steam_links (discord_id INTEGER PRIMARY KEY,steam_id TEXT NOT NULL)`)
	if err != nil {
		return nil, errors.New("could not initialize Steam links")
	}
	return &steamClient{db: db, http: integrationHTTP, baseURL: "https://api.steampowered.com", key: key}, nil
}
func (c *steamClient) save(ctx context.Context, user snowflake.ID, id string) error {
	_, err := c.db.ExecContext(ctx, "INSERT OR REPLACE INTO steam_links (discord_id,steam_id) VALUES (?,?)", user.String(), id)
	return err
}
func (c *steamClient) linked(ctx context.Context, user snowflake.ID) (string, error) {
	var id string
	err := c.db.QueryRowContext(ctx, "SELECT steam_id FROM steam_links WHERE discord_id=?", user.String()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func steamHTTPError(status int) string {
	switch status {
	case 400:
		return ":x: Steam rejected the request (400 Bad Request). Please double-check the input and try again."
	case 401, 403:
		return ":x: Steam denied access to the API key (401/403). Verify `STEAM_TOKEN`."
	case 404:
		return ":x: Steam API endpoint was not found (404). This command may need a bot update."
	case 405:
		return ":x: Steam rejected the HTTP method (405). This command may need a bot update."
	case 429:
		return ":x: Steam rate-limited this request (429). Please wait a moment and try again."
	case 500:
		return ":x: Steam had an internal server error (500). Please try again shortly."
	case 503:
		return ":x: Steam service is temporarily unavailable (503). Please try again later."
	}
	return fmt.Sprintf(":x: Steam API returned HTTP `%d`. Please try again later.", status)
}
func steamFailure(err error, lobby bool) string {
	var api *steamError
	if errors.As(err, &api) {
		if api.status != 0 {
			return steamHTTPError(api.status)
		}
		if api.kind == "network" {
			return ":x: Network error while contacting Steam. Please try again in a moment."
		}
		if api.kind == "format" {
			if lobby {
				return ":x: Steam returned an unexpected response format while fetching your lobby details."
			}
			return ":x: Steam returned an unexpected response format. Please try again later."
		}
	}
	if lobby {
		return ":x: An unexpected error occurred while trying to fetch your lobby information."
	}
	return ":x: Unexpected error while resolving your Steam account. Please try again later."
}
func steamIDHelp(input, reason string) string {
	if reason != "" {
		reason = "Reason: " + strings.TrimSpace(strings.TrimPrefix(reason, ":x:")) + "\n"
	}
	return fmt.Sprintf(":x: Could not resolve `%s` to a valid SteamID64.\n%sUse one of these formats:\n- 17-digit SteamID64 (example: `76561198000000000`)\n- Full Steam profile URL (`https://steamcommunity.com/id/<vanity>` or `/profiles/<steamid64>`)\n- Vanity name only (example: `gaben`)", input, reason)
}
func (c *steamClient) request(ctx context.Context, path string, params url.Values) (map[string]any, error) {
	if params == nil {
		params = make(url.Values)
	}
	params.Set("key", c.key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path+"?"+params.Encode(), nil)
	if err != nil {
		return nil, &steamError{kind: "unexpected"}
	}
	response, err := c.http.Do(req)
	if err != nil {
		return nil, &steamError{kind: "network"}
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, &steamError{status: response.StatusCode}
	}
	kind, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" && !strings.HasSuffix(kind, "+json") {
		return nil, &steamError{kind: "format"}
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, (2<<20)+1))
	if err != nil {
		return nil, &steamError{kind: "network"}
	}
	if len(content) > 2<<20 {
		return nil, &steamError{kind: "unexpected"}
	}
	var payload map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(content)))
	decoder.UseNumber()
	if decoder.Decode(&payload) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, &steamError{kind: "unexpected"}
	}
	result, ok := payload["response"].(map[string]any)
	if !ok {
		return nil, &steamError{kind: "unexpected"}
	}
	return result, nil
}

var steamID = regexp.MustCompile(`^[0-9]{17}$`)
var steamProfile = regexp.MustCompile(`(?i)^(?:https?://)?steamcommunity\.com/(?:id/([^/]+)|profiles/([0-9]{17}))/?$`)

func (c *steamClient) resolve(ctx context.Context, input string) (string, string) {
	vanity := strings.TrimSpace(input)
	if parts := steamProfile.FindStringSubmatch(vanity); parts != nil {
		if parts[2] != "" {
			return parts[2], ""
		}
		vanity = parts[1]
	}
	if steamID.MatchString(vanity) {
		return vanity, ""
	}
	response, err := c.request(ctx, "/ISteamUser/ResolveVanityURL/v1/", url.Values{"vanityurl": {vanity}, "url_type": {"1"}})
	if err != nil {
		return "", steamFailure(err, false)
	}
	code, _ := jsonInteger(response["success"])
	id, _ := response["steamid"].(string)
	if code == 1 && steamID.MatchString(id) {
		return id, ""
	}
	if code == 42 {
		return "", "Steam could not find that vanity profile name (success code 42)."
	}
	if message, _ := response["message"].(string); message != "" {
		return "", fmt.Sprintf("Steam returned: `%s`.", message)
	}
	if value, ok := response["success"]; ok {
		return "", fmt.Sprintf("Steam could not resolve this profile (success code `%v`).", value)
	}
	return "", "Steam returned an unexpected response while resolving this profile."
}

// Match discord.py escape_markdown(as_needed=True), which deliberately escapes
// opening markup only. RE2 has no lookbehind/lookahead, so track the last opener.
var neededBlockMarkdown = regexp.MustCompile("(?m)^>(?:>>)?[\\t-\\r\\x{001c}-\\x{001f}\\x{0085}\\p{Z}]|\\[.+\\]\\(.+\\)|^#{1,3}|^[\\t-\\r\\x{001c}-\\x{001f}\\x{0085}\\p{Z}]*-")

func escapeNeededMarkdown(text string) string {
	text = strings.ReplaceAll(text, "\\", "\\\\")
	last := map[byte]int{}
	for i := 0; i < len(text); i++ {
		if strings.ContainsRune("*`_~|", rune(text[i])) && (i == 0 || text[i-1] != text[i]) {
			last[text[i]] = i
		}
	}
	blocks := neededBlockMarkdown.FindAllStringIndex(text, -1)
	block := 0
	var out strings.Builder
	for i := 0; i < len(text); {
		if block < len(blocks) && blocks[block][0] == i {
			end := blocks[block][1]
			out.WriteByte('\\')
			out.WriteString(text[i:end])
			i = end
			block++
			continue
		}
		if i < last[text[i]] {
			out.WriteByte('\\')
		}
		out.WriteByte(text[i])
		i++
	}
	return out.String()
}
func steamLobbyResult(player map[string]any, linked, name, avatar string) (discord.MessageCreate, bool) {
	game, ok := player["gameextrainfo"].(string)
	if !ok {
		game = "Unknown Game"
	}
	app := valueString(player["gameid"], "")
	if app == "" {
		return discord.MessageCreate{Content: ":x: You are not currently in a joinable game. Please start a game and try again."}, false
	}
	lobby := valueString(player["lobbysteamid"], "")
	if lobby == "" || lobby == "0" {
		return discord.MessageCreate{Content: fmt.Sprintf(":information_source: You are currently playing **%s** (AppID: `%s`), but you don't seem to be in a joinable lobby, or your lobby details are private.", game, app)}, false
	}
	if value, ok := player["personaname"].(string); ok {
		name = value
	}
	name = escapeNeededMarkdown(name)
	if profile, _ := player["profileurl"].(string); profile != "" {
		name = "[" + name + "](" + profile + ")"
	}
	inline, block := true, false
	embed := discord.Embed{Type: discord.EmbedTypeRich, Title: "Steam Lobby Invite", Color: 0xFF3351, Fields: []discord.EmbedField{{Name: "Player", Value: name, Inline: &inline}, {Name: "Game", Value: escapeNeededMarkdown(game) + "\nAppID: `" + app + "`", Inline: &inline}, {Name: "Lobby Link", Value: fmt.Sprintf("[Join Lobby](https://taichikuji.github.io/redirector/?url=steam://joinlobby/%s/%s/%s)", app, lobby, linked), Inline: &block}}, Footer: &discord.EmbedFooter{Text: "Clicking this link requires Steam to be installed and running."}}
	if value, _ := player["avatarfull"].(string); value != "" {
		avatar = value
	}
	if avatar != "" {
		embed.Thumbnail = &discord.EmbedResource{URL: avatar}
	}
	return discord.MessageCreate{Embeds: []discord.Embed{embed}}, true
}

func steamCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{Name: "steam", Description: "Steam account linking and lobby tools.", Options: []discord.ApplicationCommandOption{
		discord.ApplicationCommandOptionSubCommand{Name: "link", Description: "Link your Discord account to a Steam ID or vanity URL.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{Name: "steam_identifier", Description: "SteamID64, Steam profile URL, or vanity name.", Required: true}}},
		discord.ApplicationCommandOptionSubCommand{Name: "lobby", Description: "Get a Steam lobby invite link if you're in a joinable game."},
	}}
}
func configureSteam(ctx context.Context, guild func() snowflake.ID, c *steamClient) bot.ConfigOpt {
	return bot.WithEventListenerFunc(func(e *events.ApplicationCommandInteractionCreate) {
		data, ok := e.Data.(discord.SlashCommandInteractionData)
		if !ok || data.CommandName() != "steam" || data.SubCommandName == nil || ctx.Err() != nil || e.GuildID() == nil || *e.GuildID() != guild() {
			return
		}
		go runSteam(ctx, e, data, c)
	})
}
func runSteam(ctx context.Context, e *events.ApplicationCommandInteractionCreate, data discord.SlashCommandInteractionData, c *steamClient) {
	outcome := trackCommand(e)
	defer outcome.finish(false)
	work, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sub := *data.SubCommandName
	if e.DeferCreateMessage(sub == "link", rest.WithCtx(work)) != nil {
		return
	}
	text := ""
	message := discord.MessageCreate{}
	success := false
	if sub == "link" {
		input, _ := data.OptString("steam_identifier")
		id, reason := c.resolve(work, input)
		if id == "" {
			text = steamIDHelp(input, reason)
		} else if c.save(work, e.User().ID, id) != nil {
			text = ":x: Could not save your Steam link. Please try again later."
		} else {
			text = fmt.Sprintf(":white_check_mark: Your Discord account is linked to SteamID: `%s`.", id)
			success = true
		}
	} else {
		id, err := c.linked(work, e.User().ID)
		if err != nil {
			text = steamFailure(err, true)
		} else if id == "" {
			text = ":information_source: Your Steam account is not linked. Please use the `/steam link <your_steam_id_or_vanity_name>` command first."
		} else {
			response, err := c.request(work, "/ISteamUser/GetPlayerSummaries/v2/", url.Values{"steamids": {id}})
			if err != nil {
				text = steamFailure(err, true)
			} else if players, ok := response["players"].([]any); !ok || len(players) == 0 {
				text = ":x: Could not retrieve your player summary from Steam. Ensure your Steam profile is public and you've linked the correct ID."
			} else if player, ok := players[0].(map[string]any); !ok {
				text = steamFailure(errors.New("unexpected player"), true)
			} else {
				name, avatar := e.User().EffectiveName(), e.User().EffectiveAvatarURL()
				if member := e.Member(); member != nil {
					name, avatar = member.EffectiveName(), member.EffectiveAvatarURL()
				}
				message, success = steamLobbyResult(player, id, name, avatar)
			}
		}
	}
	if text != "" {
		message.Content = text
	}
	message.AllowedMentions = &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}
	_, err := e.Client().Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{Content: &message.Content, Embeds: &message.Embeds, AllowedMentions: message.AllowedMentions}, rest.WithCtx(work))
	outcome.finish(success && err == nil)
}
