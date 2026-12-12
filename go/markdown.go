package main

import "regexp"

// Match discord.py escape_markdown(ignore_links=True), keeping URL punctuation
// intact. RE2's ASCII-only \s needs Python's Unicode whitespace set as well.
const markdownWhitespace = `\t-\r\x1c-\x1f\x85\p{Z}`

var discordMarkdown = regexp.MustCompile("(?m)(?P<url><[^: >]+:/[^ >]+>|(?:https?|steam)://[^" + markdownWhitespace + "<]+[^<.,:;\"'\\]" + markdownWhitespace + "])|(?P<markdown>[_\\\\~|*`]|^>(?:>>)?[" + markdownWhitespace + "]|\\[.+\\]\\(.+\\)|^#{1,3}|^[" + markdownWhitespace + "]*-)")

func escapeMarkdown(text string) string {
	return discordMarkdown.ReplaceAllStringFunc(text, func(match string) string {
		if discordMarkdown.FindStringSubmatch(match)[1] != "" {
			return match
		}
		return "\\" + match
	})
}
