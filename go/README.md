# Sakamoto-Go

An experimental port on `go-dot`. It only registers commands in one test
server. The Python bot, its deployment and database are untouched.

## Try the voice smoke test on Docker

Use a separate Discord developer bot, installed in your test server with the
bot and application command scopes. In a regular voice channel, grant it
Connect and Speak. Stop the Python **dev** bot first if it uses the same token.
Don't stop the production bot or reuse its token.

From the Go branch's repository root, on your VM:

```bash
bash go/init-docker.sh
```

The script asks for your test server ID and separate dev bot token (hidden)
unless `SAKAMOTO_GO_GUILD_ID` and `SAKAMOTO_GO_TOKEN` are already set. It builds
and runs a foreground test container; Ctrl-C stops and removes it. No Python
`.env` is read. Don't include your token in logs or chat.

Wait for `Sakamoto-Go is ready`. Run `/sakamoto-go` to check the private
reply. Join voice and run `/sakamoto-go-voice`: expect a beep, then a
disconnect. Run it twice to check that the bot can rejoin.

To test a mounted file instead, stop that container and start it with:

```bash
bash go/init-docker.sh go/test-chime.opusframes
```

The same voice command should play two rising notes and disconnect. Only that
file is mounted, read-only. This smoke test accepts readable `.opusframes`
clips up to five seconds (20 ms Opus packets with a four-byte little-endian
length prefix), not MP3s, URLs, or audio paths from Discord.

## Native builds and offline checks

The default build has no voice or native library dependency. From this
directory, with Go 1.27 or newer, `go test ./...` tests it and `go run .` runs
the text-only bot with the same environment variables.

The `voicesmoke` and `daveprobe` tags need a C compiler and Discord's
[libdave 1.1.0](https://github.com/discord/libdave/releases/tag/v1.1.0%2Fcpp).
Follow [GoDave's setup](https://github.com/disgoorg/godave/tree/v0.3.0#libdave-installation)
so `pkg-config --cflags --libs dave` and the Linux loader find the library.

```sh
CGO_ENABLED=1 go test -tags voicesmoke,daveprobe ./...
CGO_ENABLED=1 go run -tags voicesmoke .
```

The tests run without credentials or network calls to Discord. They check
native DAVE session setup, audio frames, cleanup and repeated playback against
local stand-ins. They do not prove live Discord playback.
