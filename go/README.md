# Sakamoto-Go

An experimental port on `go-dot`. The Python bot and its deployment remain
unchanged. This first milestone connects to Discord and answers
`/sakamoto-go` privately in one test server. It does not register global
commands, play audio, or open the Python database.

## Run locally

Use Go 1.27 or newer. Create a separate Discord application/bot for testing,
install it in a test server with the bot and application command scopes, and
set `SAKAMOTO_GO_TOKEN` to that bot's token and `SAKAMOTO_GO_GUILD_ID` to
the test server's ID. Do not reuse the production bot's token.

From this directory:

```sh
go test ./...
go run .
```

In Discord, run `/sakamoto-go` and check for the private online reply. Stop
the process with Ctrl-C. The guild command is upserted, so restarting does
not add duplicates or replace unrelated commands.

## Next milestone

Prove voice playback with DisGo and DAVE on Linux ARM64 before porting the
full music stack. Start with a known local audio fixture and test join,
play, stop, disconnect and reconnect; then add FFmpeg and yt-dlp. Keep
the Go runtime, secrets and database separate from the existing bot.
