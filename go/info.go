package main

import (
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

func infoCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{Name: "info", Description: "Learn about Sakamoto and check its uptime."}
}

func reply(event *events.ApplicationCommandInteractionCreate, guildID snowflake.ID, startedAt time.Time) error {
	data, ok := event.Data.(discord.SlashCommandInteractionData)
	if id := event.GuildID(); guildID == 0 || id == nil || *id != guildID || !ok {
		return nil
	}
	switch data.CommandName() {
	case commandName:
		if !developmentProbes {
			return nil
		}
		err := event.CreateMessage(discord.MessageCreate{
			Content: "Sakamoto-Go is online.",
			Flags:   discord.MessageFlagEphemeral,
		})
		if err == nil {
			slog.Info("Replied to Sakamoto-Go test command", "guild_id", guildID)
		}
		trackCommand(event).finish(err == nil)
		return err
	case "info":
		err := event.CreateMessage(discord.MessageCreate{
			Embeds: []discord.Embed{infoEmbed(time.Since(startedAt), event.Client().Caches.GuildsLen())},
		})
		trackCommand(event).finish(err == nil)
		return err
	default:
		return nil
	}
}

func infoEmbed(uptime time.Duration, servers int) discord.Embed {
	inline := true
	return discord.Embed{
		Type:  discord.EmbedTypeRich,
		Title: "Sakamoto",
		Color: 0xFF3351,
		Fields: []discord.EmbedField{
			{Name: "Uptime", Value: fmt.Sprintf("%dh %dm", uptime/time.Hour, uptime/time.Minute%60), Inline: &inline},
			{Name: "Servers", Value: fmt.Sprint(servers), Inline: &inline},
			{Name: "Runtime", Value: "Go " + strings.TrimPrefix(runtime.Version(), "go"), Inline: &inline},
			{Name: "OS", Value: infoPlatform(), Inline: &inline},
			{Name: "Project", Value: "[GitHub](https://github.com/taichikuji/Sakamoto)", Inline: &inline},
		},
	}
}
