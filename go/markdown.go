package main

import (
	"regexp"
	"strings"
)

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
