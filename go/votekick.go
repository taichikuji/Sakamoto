package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func votekickCommand() discord.SlashCommandCreate {
	return discord.SlashCommandCreate{Name: "votekick", Description: "Start a vote to kick a user from the current voice channel.", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionUser{Name: "member", Description: "Member to vote to remove from the current voice channel.", Required: true}}}
}
func voteQuorum(eligible int) int { return (eligible*2 + 2) / 3 }

type voteStart struct {
	guild, callerVoice, targetVoice, caller, target snowflake.ID
	callerMember, targetBot, duplicate              bool
}

func voteStartError(input voteStart) string {
	if input.guild == 0 {
		return ":x: This command can only be used in a server."
	}
	if !input.callerMember {
		return ":x: You must be a member of this server to use this command."
	}
	if input.callerVoice == 0 {
		return ":x: You must be in a voice channel to start a votekick."
	}
	if input.targetVoice != input.callerVoice {
		return fmt.Sprintf(":x: <@%s> is not in your voice channel.", input.target)
	}
	if input.target == input.caller {
		return ":x: You cannot votekick yourself."
	}
	if input.targetBot {
		return ":x: You cannot votekick a bot."
	}
	if input.duplicate {
		return fmt.Sprintf(":x: A votekick for <@%s> is already in progress.", input.target)
	}
	return ""
}
func voteInitialEmbed(name string, starter snowflake.ID, required int) discord.Embed {
	inline := true
	return discord.Embed{Type: discord.EmbedTypeRich, Title: "Votekick for " + name, Description: fmt.Sprintf("Started by <@%s>.", starter), Color: 0xFF3351, Fields: []discord.EmbedField{{Name: "Yes votes required", Value: fmt.Sprint(required), Inline: &inline}, {Name: "Votes", Value: "Yes: 0 · No: 0", Inline: &inline}}, Footer: &discord.EmbedFooter{Text: "Closes after 60 seconds of inactivity."}}
}
func voteButtons(id snowflake.ID, ended bool) []discord.LayoutComponent {
	return []discord.LayoutComponent{discord.NewActionRow(discord.NewSuccessButton("Yes", "votekick:"+id.String()+":yes").WithDisabled(ended), discord.NewDangerButton("No", "votekick:"+id.String()+":no").WithDisabled(ended))}
}

type voiceVote struct {
	mu                                  sync.Mutex
	id, guild, channel, target, starter snowflake.ID
	required                            int
	embed                               discord.Embed
	yes, no                             map[snowflake.ID]bool
	ended                               bool
	epoch                               uint64
	timer                               *time.Timer
	outcome                             *commandOutcome
	update                              func(context.Context, discord.Embed, []discord.LayoutComponent) error
}

func newVoiceVote(id, guild, channel, target, starter snowflake.ID, name string, required int) *voiceVote {
	return &voiceVote{id: id, guild: guild, channel: channel, target: target, starter: starter, required: required, embed: voteInitialEmbed(name, starter, required), yes: make(map[snowflake.ID]bool), no: make(map[snowflake.ID]bool)}
}

// The runtime holds mu across validation and recording to prevent parallel ballots.
func (v *voiceVote) voterError(user, userChannel, targetChannel snowflake.ID) string {
	if v.ended {
		return "This votekick has ended."
	}
	if user == 0 || userChannel != v.channel {
		return ":x: You must be in the original voice channel to vote."
	}
	if user == v.target {
		return ":x: The votekick target cannot vote."
	}
	if targetChannel != v.channel {
		return ":x: The votekick target is no longer in the voice channel."
	}
	if v.yes[user] || v.no[user] {
		return ":x: You have already voted."
	}
	return ""
}
func (v *voiceVote) ballot(user snowflake.ID, yes bool) {
	if yes {
		v.yes[user] = true
	} else {
		v.no[user] = true
	}
	v.embed.Fields[1].Value = fmt.Sprintf("Yes: %d · No: %d", len(v.yes), len(v.no))
}
func (v *voiceVote) finish(outcome string, simulation bool) discord.Embed {
	v.ended = true
	if v.timer != nil {
		v.timer.Stop()
	}
	v.epoch++
	embed := v.embed
	embed.Fields = append([]discord.EmbedField(nil), v.embed.Fields...)
	embed.Footer = nil
	switch outcome {
	case "expired":
		embed.Title = "Votekick expired"
		embed.Description = fmt.Sprintf("The vote to remove <@%s> closed without enough votes.", v.target)
		embed.Color = 0x979C9F
	case "passed":
		embed.Title = "Votekick passed"
		embed.Description = fmt.Sprintf("<@%s> was removed from the voice channel.", v.target)
		embed.Color = 0x2ECC71
	default:
		embed.Title = "Votekick ended"
		embed.Description = fmt.Sprintf("<@%s> was not removed from the voice channel.", v.target)
		embed.Color = 0xE74C3C
	}
	if simulation && outcome == "passed" {
		embed.Title += " (simulation)"
		embed.Description = fmt.Sprintf("SIMULATION: removal and rejoin-block actions for <@%s> were simulated; no member was moved.", v.target)
	}
	v.embed = embed
	return embed
}
