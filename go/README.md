# Sakamoto-Go

The Go bot builds entirely from this directory. The native image includes
FFmpeg, libdave and the standalone yt-dlp executable. There is no system
Python or Python bot dependency. yt-dlp bundles its own interpreter.

## Runtime modes

Build the full bot from the repository root with `docker build --target candidate -t sakamoto-go go`. This image has no diagnostic commands.

**Development is the default.** Use a separate development application. With Docker Compose, put its TOKEN in the repository development .env and run

```sh
SAKAMOTO_GO_DOCKER_TARGET=candidate bash go/init-docker.sh
```

The launcher uses a secret file. Direct runs with `--development` or no arguments accept SAKAMOTO_GO_TOKEN or TOKEN. Only the selected guild receives commands. Set SAKAMOTO_GO_GUILD_ID if the bot belongs to multiple guilds. No development path inspects, removes or creates globals. The optional key is SAKAMOTO_GO_STEAM_TOKEN. Destructive moderation is disabled unless SAKAMOTO_GO_MODERATION_GUILD_ID equals the selected guild.

**Production requires explicit activation and separate deployment approval.** The full binary accepts `--production` with TOKEN and optional STEAM_TOKEN. Development overrides are rejected. No application or guild IDs are needed. The bot registers global commands restricted to server contexts on startup. Owner /sync and mention sync refresh globals and replace the invoking guild's local catalogue with an empty list, matching the Python tree with no guild-specific commands. Server permissions and saved settings govern moderation. Enable Message Content for redirects and mention sync.

For a future approved cutover, stop the old writer and follow the snapshot procedure below. Prepare a private environment file containing TOKEN, optional STEAM_TOKEN and SAKAMOTO_DATA_DIR pointing to the absolute directory holding the writable copy named sakamoto-go.sqlite. Ensure UID 65534 can access that directory and write the file. Validate with `docker compose --env-file /path/to/private.env -f go/compose.production.yml config --quiet`. Only after approval, use the same prefix with `up -d --build`. Check Docker health and /info. Stop with the same prefix and `down` before rollback. Never point either mode at a live Python volume.

## SQLite copy and rollback

Rehearse with synthetic or authorized development data. Stop writers and
keep the source directory intact, including any SQLite WAL and SHM files.
Build the candidate and create a fresh destination directory on a filesystem
that supports hard links. For a test copy readable by your local user, run

```sh
docker build --target candidate -t sakamoto-go go
mkdir -p go-rehearsal
docker run --rm --network none --user "$(id -u):$(id -g)" \
  -v "$PWD/legacy-copy:/source:ro" -v "$PWD/go-rehearsal:/copy" \
  sakamoto-go --snapshot /source/sakamoto.sqlite /copy/sakamoto-go.sqlite
```

The snapshot checks for known tables, copies committed data with SQLite
and verifies integrity before publishing the new file. A pre-existing
destination causes failure. Mount the destination directory at `/app/data`
and run with the same UID/GID or grant the container user (65534) write
access to the copy and its directory. Never share a writable database
between versions. The Compose launcher uses a separate volume by default.

To roll back, stop Go and keep its database for reconciliation. Restore the
original Python service with its untouched volume. Writes made after the
snapshot are absent from that original. Reconcile any pending rejoin bans
and temporary channels before switching writers. Original active rooms
without stored owners cannot recover owner-only controls automatically.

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
It builds the text-only Docker target by default. To run the voice target
without mounting a test clip, use `SAKAMOTO_GO_DOCKER_TARGET=voice bash go/init-docker.sh`.
Both targets check the gateway health marker every 30 seconds. The marker
expires after 45 seconds. A failed health check does not restart the process.

The application owner can use `/load`, `/unload` and `/reload` with a compiled
extension name such as `integrations.anilist`. Use `/sync` to refresh the guild
catalogue after adding or removing commands. Replacing source code requires
a new binary. The shared playback engine survives a music module reload.

Leave `SAKAMOTO_GO_MODERATION_GUILD_ID` unset for ordinary development.
Setting it to the selected guild ID enables real message deletion, softbans,
voice disconnections and temporary permission changes. Pending rejoin bans
are only processed with that setting enabled.
If the bot is only in one server, that server is detected automatically.
If it is in several, set `SAKAMOTO_GO_GUILD_ID` in your environment to select
one. Development never registers global commands. An explicit `SAKAMOTO_GO_TOKEN`
overrides the file. Don't include your token in logs or chat.

Development SQLite state lives in `data/sakamoto-go.sqlite` inside the separate
Compose `development_data` volume. Stopping/removing test containers preserves
it. Python's database is not mounted. Owner `/analytics` reports only aggregate
command outcomes with 90-day UTC retention, and `/sync` registers commands only
in this test guild. Test coverage is tracked in `MIGRATION.md`.

Steam is optional. For development, explicitly export `SAKAMOTO_GO_STEAM_TOKEN`
in the launcher's environment; the optional Compose file passes it as a secret,
not a container environment variable. The launcher does not read `STEAM_TOKEN`
from Python's `.env`. Without a development key (or if its SQLite setup fails),
Steam stays disabled and core commands still start. Links use only the separate
development database. Never paste the key into chat or logs.

Wait for `Sakamoto is ready`, then run `/sakamoto-go` in the test server.
Expect the private reply `Sakamoto-Go is online.` and the container log
`Replied to Sakamoto-Go test command`. Stop with Ctrl-C: expect
`Sakamoto stopped` and no remaining migration container. Repeat the launch
to check reconnection. These real checks, on ARM64, are required
for acceptance; compilation and stand-in tests do not complete the milestone.

`/info` reports uptime, server count, runtime, platform and project link in a
public embed. The original title and fields now match a pinned Python payload,
with truthful Go runtime and native Linux OS/machine labels. The earlier public
development reply passed on ARM64; final restored UI confirmation is pending.
See [migration notes](../MIGRATION-NOTES.md).
Never run two instances with the same development token. Startup replaces this
development app's selected-guild catalogue in one request, removing stale
registrations from previous experiments.

## Local voice gate

Use Connect and Speak in a regular test voice channel. Selecting a local audio
file enables the native voice Docker target, `/sakamoto-go-voice`, and
`/sakamoto-go-voice-stop`. The local-track harness itself does not validate radio, queues or providers;
the same native development target also includes their candidate commands.

To test a regular WAV instead, stop that container and start it with:

```bash
bash go/init-docker.sh go/test-chime.wav
```

The bundled chime only checks a short join/leave; it cannot pass the gate.
For acceptance, supply a real local track and listen for at least 60 seconds.
The launcher mounts only the selected file, read-only. FFmpeg converts up to
180 seconds of a WAV (maximum 40 MiB) into 20 ms Opus packets, then exits before
playback. Length-prefixed `.opusframes` files also work. Discord cannot supply
paths or URLs. A missing file still falls back to the inherited tone, which
does not count as evidence.

Run `/sakamoto-go-voice` twice during playback: the second request must be
rejected while the first continues. `/sakamoto-go-voice-stop` must be called
from the same voice channel and cancels preparation/playback, closes voice and
releases the test session after cleanup. SIGTERM also waits for this cleanup.

Require the logs `Voice DAVE negotiated` with protocol > 0 and
`DAVE encrypted Opus frame` from the real golibdave provider. Progress logs and
audible music must persist past 60 seconds. Then temporarily interrupt only
the test container's network and restore it; require audible automatic recovery
without another slash command or manual rejoin. A clean failure closes voice
but does not pass recovery. Record the actual result in `MIGRATION-NOTES.md`.

The local-track prerequisite passed on 2026-12-12: sustained real DAVE piano on
ARM64, audible automatic recovery after an eight-second test network cut,
duplicate rejection and explicit-stop cleanup. The main gateway also stopped
cleanly under race instrumentation. This does not accept provider streams,
Radio Garden, queue behavior, long-outage/fresh-session recovery or production
capacity. Preserve the earlier failed attempts in the migration notes.

An optional `TestLiveLocalTrack` integration probe is available with both native
tags. It is skipped unless `SAKAMOTO_GO_LIVE_VOICE=1` is set. Run it in the native
container with `/run/secrets/dev_token` and `/test-audio.wav` mounted read-only,
and `SAKAMOTO_GO_LIVE_VOICE_CHANNEL` set to the regular test voice channel ID:

```sh
CGO_ENABLED=1 go test -race -tags voicesmoke,daveprobe \
  -run '^TestLiveLocalTrack$' -v -timeout 7m
```

Stop the other development instance first. The probe is restricted to the guild specified in
`SAKAMOTO_GO_GUILD_ID`; it registers no commands or changes to application data.
It waits for a human listener, sends 120 seconds of the mounted music using real
DAVE, then cancels and checks connection removal. Interrupt only its test
container network after 70 seconds, restore it at the same IP, and record both
the observed interruption and the listener's report. Transport success alone
does not pass the audible recovery gate. The production-style slash harness
above remains available for interaction, duplicate and explicit-stop checks.

The native target also exposes the `/play query:<URL>` and `/stop` migration
candidate, including YouTube text search and the original autocomplete. It
resolves real provider metadata with pinned yt-dlp, copies only
confirmed YouTube 251/Opus and transcodes other audio with FFmpeg. These commands
include the original queue, skip, four queue-card controls, URL playlists and
partial availability. Stage admission, HLS playlists and interrupted radio recovery are
implemented. Stage speaker state remains unverified.
Clear HLS includes delta updates, gaps, discontinuities and map changes. Whole-segment AES-128 supports playlist-provided identity keys and segments up to 16 MiB. SAMPLE-AES and DRM are unsupported. The default text target
has no extractor or native audio dependency. The native candidate registers
the original `/radio search` and `/radio balloon`, including autocomplete, and
shares music's queue, controls and `/stop`; human playback and recovery passed on 2026-12-31.
Startup removes stale experiment commands from this development app in the
selected guild.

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

For an explicit real extractor/HTTP/FFmpeg check (no Discord credentials), install
the pinned yt-dlp executable used by the native Docker target and run:

```sh
SAKAMOTO_CHECK_MUSIC_URL='https://www.youtube.com/watch?v=dQw4w9WgXcQ' \
  CGO_ENABLED=1 go test -tags voicesmoke,daveprobe \
  -run '^TestMusicLiveURLPipeline$' -v -timeout 2m
```

This checks at least 60 seconds of actual provider audio using a stand-in voice
transport; it never replaces Discord/listening checks in `MIGRATION.md`.


### Offline audio checks

With Go and FFmpeg on PATH, these checks exercise the actual HTTP reader,
Ogg parser, FFmpeg and gateway marker without downloading SDK dependencies.

```sh
go vet -tags voicesmoke audio*.go health*.go
go test -race -tags voicesmoke audio*.go health*.go
```
