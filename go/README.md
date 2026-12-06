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

Docker Compose v2 reads the repository root's `.env` and passes only `TOKEN`
from it as a container secret, not a container environment variable. Use the
one you already use for the Python **dev** bot on this VM, not production.
The launcher builds and runs a foreground test container under the separate
`sakamoto-go` Compose project; Ctrl-C stops and removes the container.
If the bot is only in one server, that server is detected automatically.
If it is in several, set `SAKAMOTO_GO_GUILD_ID` in your environment to select
one. The bot never registers global commands. An explicit `SAKAMOTO_GO_TOKEN`
overrides the file. Don't include your token in logs or chat.

Wait for `Sakamoto-Go is ready`. Run `/sakamoto-go` to check the private
reply, or `/info` to see uptime, server count, Go version, OS and
architecture. Join voice and run `/sakamoto-go-voice`: expect a beep, then a
disconnect. Run it twice to check that the bot can rejoin.

To test a regular WAV instead, stop that container and start it with:

```bash
bash go/init-docker.sh go/test-chime.wav
```

The same command plays two rising notes and disconnects. The launcher
mounts only the selected file, read-only. FFmpeg in the container converts
the first five seconds of a WAV (up to 5 MiB) into 20 ms Opus packets. The
existing `go/test-chime.opusframes` still works without conversion. This
test does not accept paths or URLs from Discord.

## Try live radio

With the same launcher and developer token, join a voice channel and run
`/radio play`. The current preview plays one built-in live station,
[Radio Paradise](https://www8.radioparadise.com/rp3.php?file=links&name=Listen).
Use `/radio stop` from the same voice channel to disconnect. The voice test
and radio cannot run at the same time. Radio Garden search, shuffle and
queues are not part of this first slice.

## Native builds and offline checks

The default build has no voice or native library dependency. From this
directory, with Go 1.27 or newer, `go test ./...` tests it and `go run .` runs
the text-only bot with an explicit `SAKAMOTO_GO_TOKEN` environment variable.

The `voicesmoke` and `daveprobe` tags need a C compiler and Discord's
[libdave 1.1.0](https://github.com/discord/libdave/releases/tag/v1.1.0%2Fcpp).
Follow [GoDave's setup](https://github.com/disgoorg/godave/tree/v0.3.0#libdave-installation)
so `pkg-config --cflags --libs dave` and the Linux loader find the library.

```sh
CGO_ENABLED=1 go test -tags voicesmoke,daveprobe ./...
CGO_ENABLED=1 go run -tags voicesmoke .
```

The tests run without credentials or network calls to Discord. Install FFmpeg
with libopus to exercise the WAV conversion tests. The tests check
native DAVE session setup, audio frames, cleanup and repeated playback against
local stand-ins. They do not prove live Discord playback.
