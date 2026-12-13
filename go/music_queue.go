//go:build voicesmoke

package main

import (
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
)

type musicTrack struct {
	Source, Title, Duration string
	stream                  string
	copyOpus                bool
	started                 chan bool
	playlist                *playlistStart
}

type playlistResult struct {
	track  *musicTrack
	queued int
}
type playlistStart struct {
	result    chan playlistResult
	remaining int
	reported  bool
}

func musicPlaylistStarted(track *musicTrack, queued int) string {
	return fmt.Sprintf(":notes: Started playlist. Now playing: **%s**\n:ballot_box_with_check: Added %d tracks to the queue.", escapeMarkdown(track.Title), queued)
}

func musicPlaylistEntries(info *musicMetadata) []*musicTrack {
	tracks := make([]*musicTrack, 0, len(info.Entries))
	for _, entry := range info.Entries {
		if entry == nil {
			continue
		}
		source := entry.sourceURL("")
		if _, err := directAudioURL(source); err != nil {
			continue
		}
		tracks = append(tracks, &musicTrack{Source: source, Title: entry.title(), Duration: entry.duration()})
	}
	return tracks
}

func musicQueueCommands() []discord.SlashCommandCreate {
	minimum := 1
	return []discord.SlashCommandCreate{
		{Name: "queue", Description: "Show the current music queue, up to 10 items."},
		{Name: "skip", Description: "Skip the current song, or multiple songs if specified.", Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionInt{Name: "amount", Description: "The amount of songs to skip (defaults to 1).", MinValue: &minimum},
		}},
	}
}

func musicQueueEmbed(current *musicTrack, queued []*musicTrack, paused bool, skipped *musicTrack) discord.Embed {
	var sections []string
	if current != nil && current == skipped {
		sections = append(sections, "Current track skipped.")
	} else if current != nil {
		heading := "Now Playing"
		if paused {
			heading = "Paused"
		}
		sections = append(sections, fmt.Sprintf("**%s**\n[%s](%s) [`%s`]", heading, escapeNeededMarkdown(cutRunes(current.Title, 100)), current.Source, current.Duration))
	}
	if len(queued) > 0 {
		lines := []string{"**Up Next**"}
		for i, track := range queued {
			if i == 10 {
				break
			}
			lines = append(lines, fmt.Sprintf("`%d.` %s [`%s`]", i+1, escapeNeededMarkdown(cutRunes(track.Title, 100)), track.Duration))
		}
		sections = append(sections, strings.Join(lines, "\n"))
	}
	description := strings.Join(sections, "\n\n")
	if description == "" {
		description = "The music queue is empty."
	}
	plural := "s"
	if len(queued) == 1 {
		plural = ""
	}
	foot := fmt.Sprintf("%d track%s queued", len(queued), plural)
	if len(queued) > 10 {
		foot += fmt.Sprintf(" • %d not shown", len(queued)-10)
	}
	foot += " · Snapshot; buttons control live playback"
	return discord.Embed{Type: discord.EmbedTypeRich, Title: "Music queue", Description: description, Color: 0xFF3351, Footer: &discord.EmbedFooter{Text: foot}}
}

func musicQueueButtons(id string, disabled bool) []discord.LayoutComponent {
	return []discord.LayoutComponent{discord.NewActionRow(
		discord.NewSecondaryButton("Pause / Resume", "music:"+id+":pause").WithDisabled(disabled),
		discord.NewSecondaryButton("Skip", "music:"+id+":skip").WithDisabled(disabled),
		discord.NewSecondaryButton("Shuffle", "music:"+id+":shuffle").WithDisabled(disabled),
		discord.NewDangerButton("Stop & disconnect", "music:"+id+":stop").WithDisabled(disabled),
	)}
}
