package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestSocialRedirectPythonCases(t *testing.T) {
	data, err := os.ReadFile("testdata/redirect.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Input, Rewritten, Escaped string }
	if err = json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tt := range cases {
		t.Run(tt.Input, func(t *testing.T) {
			if got := socialReplacer.Replace(tt.Input); got != tt.Rewritten {
				t.Fatalf("rewrite=%q want %q", got, tt.Rewritten)
			}
			got := strings.Join(redirectChunks(tt.Input), "")
			if tt.Rewritten == tt.Input {
				if got != "" {
					t.Fatal("replied without a replacement")
				}
				return
			}
			if got != tt.Escaped {
				t.Fatalf("escaped=%q want %q", got, tt.Escaped)
			}
		})
	}
}

func TestRedirectLongEscapedMessagesPreserveContent(t *testing.T) {
	input := strings.Repeat("*", 1700) + "😀 https://x.com/a"
	chunks := redirectChunks(input)
	if len(chunks) < 2 || strings.Join(chunks, "") != escapeRedirect(socialReplacer.Replace(input)) {
		t.Fatal("lost long message content")
	}
	for _, chunk := range chunks {
		if len(utf16.Encode([]rune(chunk))) > 2000 {
			t.Fatal("chunk exceeds Discord limit")
		}
	}
}
