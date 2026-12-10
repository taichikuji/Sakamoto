# Sakamoto-Go

An experimental port on `go-migration`, based on the local `go-dot` commit
recorded in [MIGRATION.md](../MIGRATION.md). It only registers commands in one test
server. The Python bot, its deployment and database are untouched.

## Base milestone on Linux ARM64

Use a separate Discord developer bot, installed in your test server with the
bot and application command scopes. Stop the Python **dev** bot first if it uses the same token.
Don't stop the production bot or reuse its token.

From the Go branch's repository root, on your VM:

```bash
bash go/init-docker.sh
```

Docker Compose v2 reads the repository root's `.env` and passes only `TOKEN`
from it as a container secret, not a container environment variable. Use the
one you already use for the Python **dev** bot on this VM, not production.
The launcher builds and runs a foreground test container under the separate
`sakamoto-go-migration` Compose project; Ctrl-C stops and removes the container.
It builds the text-only Docker target by default; no voice or radio is enabled.
If the bot is only in one server, that server is detected automatically.
If it is in several, set `SAKAMOTO_GO_GUILD_ID` in your environment to select
one. The bot never registers global commands. An explicit `SAKAMOTO_GO_TOKEN`
overrides the file. Don't include your token in logs or chat.

Wait for `Sakamoto-Go is ready`, then run `/sakamoto-go` in the test server.
Expect the private reply `Sakamoto-Go is online.` and the container log
`Replied to Sakamoto-Go test command`. Stop with Ctrl-C: expect
`Sakamoto-Go stopped` and no remaining migration container. Repeat the launch
to check reconnection. These real checks, on ARM64, are required
for acceptance; compilation and stand-in tests do not complete the milestone.

`/info` reports uptime, server count, runtime, platform and project link in a
public embed. Its inherited implementation passed parity checks and a real
development-guild test on Linux ARM64; see [migration notes](../MIGRATION-NOTES.md).
Never run two instances with the same development token. The base upserts its
guild commands without deleting unrelated registrations from previous experiments.

## Inherited voice experiments (unaccepted)

These are not a completed voice port. They require Connect and Speak in a
regular voice channel. Selecting a local audio file enables the old voice
Docker target and its `/sakamoto-go-voice` and `/radio` commands.

To test a regular WAV instead, stop that container and start it with:

```bash
bash go/init-docker.sh go/test-chime.wav
```

The same command plays two rising notes and disconnects. The launcher
mounts only the selected file, read-only. FFmpeg in the container converts
the first five seconds of a WAV (up to 5 MiB) into 20 ms Opus packets. The
existing `go/test-chime.opusframes` still works without conversion. This
test does not accept paths or URLs from Discord.

### Inherited live radio

With the explicit audio-file launch above and developer token, join a voice channel and run
`/radio search query:BBC Radio 6 Music`. It plays the first station match from
Radio Garden. Use `/radio stop` from the same voice channel to disconnect.
The voice test and radio cannot run at the same time. Autocomplete, random
station selection and queues are not part of this slice.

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
