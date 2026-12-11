package main

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

var socialReplacer = func() *strings.Replacer {
	var pairs []string
	for _, pair := range [][2]string{{"x.com", "fixupx.com"}, {"twitter.com", "fixupx.com"}, {"bsky.social", "fxbsky.app"}, {"bsky.app", "fxbsky.app"}, {"tiktok.com", "vm.tnktok.com"}, {"vm.tiktok.com", "vm.tnktok.com"}, {"instagram.com", "oginstagram.com"}} {
		for _, prefix := range []string{"http://", "http://www.", "https://", "https://www."} {
			pairs = append(pairs, prefix+pair[0]+"/", "https://"+pair[1]+"/")
		}
	}
	return strings.NewReplacer(pairs...)
}()

// Match discord.py escape_markdown(ignore_links=True), keeping URL punctuation intact.
// Go's RE2 \s is ASCII-only; Python also includes Unicode separators and C0
// information separators. Keep the same set both inside and outside classes.
const redirectWhitespace = `\t-\r\x1c-\x1f\x85\p{Z}`

var redirectMarkdown = regexp.MustCompile("(?m)(?P<url><[^: >]+:/[^ >]+>|(?:https?|steam)://[^" + redirectWhitespace + "<]+[^<.,:;\"'\\]" + redirectWhitespace + "])|(?P<markdown>[_\\\\~|*`]|^>(?:>>)?[" + redirectWhitespace + "]|\\[.+\\]\\(.+\\)|^#{1,3}|^[" + redirectWhitespace + "]*-)")

func escapeRedirect(text string) string {
	return redirectMarkdown.ReplaceAllStringFunc(text, func(match string) string {
		if redirectMarkdown.FindStringSubmatch(match)[1] != "" {
			return match
		}
		return "\\" + match
	})
}

func redirectChunks(text string) []string {
	if !strings.Contains(text, "http://") && !strings.Contains(text, "https://") {
		return nil
	}
	fixed := socialReplacer.Replace(text)
	if fixed == text {
		return nil
	}
	fixed = escapeRedirect(fixed)
	var chunks []string
	start, units := 0, 0
	for i, r := range fixed {
		n := 1
		if utf16.IsSurrogate(r) || r > 0xffff {
			n = 2
		}
		if units+n > 2000 {
			chunks = append(chunks, fixed[start:i])
			start = i
			units = 0
		}
		units += n
	}
	return append(chunks, fixed[start:])
}

func configureRedirect(ctx context.Context, guild func() snowflake.ID) []bot.ConfigOpt {
	return []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(gateway.IntentGuildMessages, gateway.IntentMessageContent)),
		bot.WithEventListenerFunc(func(e *events.MessageCreate) {
			if ctx.Err() != nil || e.GuildID == nil || *e.GuildID != guild() || e.Message.Author.Bot {
				return
			}
			messages := redirectChunks(e.Message.Content)
			if len(messages) == 0 {
				return
			}
			go func() {
				for _, content := range messages {
					send, cancel := context.WithTimeout(ctx, 5*time.Second)
					_, err := e.Client().Rest.CreateMessage(e.ChannelID, discord.MessageCreate{Content: content, AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}}, rest.WithCtx(send))
					cancel()
					if err != nil {
						if ctx.Err() == nil {
							slog.Warn("Could not send social redirect")
						}
						return
					}
				}
			}()
		}),
	}
}
