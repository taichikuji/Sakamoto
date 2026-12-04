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

## Offline voice probe

The bot still has no voice command. The opt-in probe wires DisGo to GoDave
0.3.0 and requires a C toolchain and Discord's
[libdave 1.1.0](https://github.com/discord/libdave/releases/tag/v1.1.0%2Fcpp)
for the target architecture. Follow [GoDave's setup](https://github.com/disgoorg/godave/tree/v0.3.0#libdave-installation)
so `pkg-config --cflags --libs dave` finds the headers and linker library,
and the runtime loader can find `libdave.so` on Linux. The normal bot build
and test still work without it.

```sh
CGO_ENABLED=1 go test -tags daveprobe -run TestOfflineDAVEVoice -v .
```

No token or Discord access is needed. The test verifies a local join request,
native MLS key-package creation, a local Opus frame, teardown, and a fresh
connection. It does not negotiate an encrypted media session or send audio.

Next: validate voice join, playback, stop and reconnect with the separate
test bot before adding FFmpeg, yt-dlp or a queue.
