# Migration notes

## Decisions

- The latest instruction supersedes starting from `main`: reuse local `go-dot`, without recovering old commits or publishing it. A separate worktree avoids mixing the user's uncommitted skill edit with migration changes.
- Preserve the working DisGo entry point and inherited `/info`. No new package hierarchy, database, or music work. Existing voice/radio code remains experimental behind build tags.
- Docker defaults to a text-only target, without libdave/FFmpeg. Explicit audio-file launches retain the old voice target for later investigation. The Compose project, container and image use `sakamoto-go-migration`, separate from Python and previous Go experiments.
- Log successful test replies only after Discord accepts them; log shutdown and treat cancellation during startup as a normal stop. No credentials or message contents are logged by these additions.
- The user confirmed the original `.env` contains the separate development `TOKEN`. Initial validation used an ignored symlink in the temporary worktree. Checks and the milestone commit now use `/home/taichums/projects/Sakamoto`; its existing `.env` and the local skill edit are excluded.

## Evidence — 2026-12-10

- Host and Docker: Linux ARM64 (`aarch64`). Cached Go toolchain: `go1.27.4 linux/arm64`.
- Before edits: inherited default `go test ./...` and `go vet ./...` passed in the cached ARM64 build image, offline and without credentials.
- After edits: `gofmt`, `go test ./...`, `go vet ./...`, and `go test -race ./...` passed in the cached ARM64 toolchain container. `bash -n go/init-docker.sh` and `git diff --check` passed.
- `docker build --platform linux/arm64 --target text` passed; the actual runtime is `linux/arm64`, user `65534:65534`, with neither FFmpeg nor libdave present.
- `bash go/init-docker.sh` built and connected to real Discord at 18:54 UTC; it registered `/sakamoto-go` and the inherited `/info` only in the sole guild `1356701592157556987`.
- At 18:56:10 UTC Discord accepted the test-command response. The user confirmed `Sakamoto-Go is online.` and `Only you can see this`. SIGTERM closed the bot at 18:56:26 UTC; the foreground launcher exited 0.
- A second launch reconnected and registered successfully at 18:56:47 UTC. Actual terminal Ctrl-C closed it at 18:57:09 UTC, again exiting 0. No second slash-command invocation was requested.
- Initial validation cleanup confirmed: no migration containers remained, and the migration Compose network was removed. Images/build caches were retained. Original `main`/`go-dot` SHAs and the local skill edit were unchanged; no commits or pushes were made during that validation.
- Before the authorized local commit, reviewed the diff in `/home/taichums/projects/Sakamoto` on `go-migration`. Repeated `gofmt -d main.go main_test.go` (no differences), `go test -count=1 ./...`, `go vet ./...`, and `go test -race -count=1 ./...` using this checkout's `go/` directory in the offline ARM64 toolchain container: all passed. Shell syntax and diff whitespace checks also passed. No new live Discord or voice test was run.

## `/info` review — 2026-12-10

- Compared only `extensions/general/info.py`, its focused test in `tests/test_ui_polish.py`, and the guild-only gate/start clock in `main.py` at the pinned Python SHA, against the existing Go entry point. Started from `b8f9957` on `go-migration`.
- Contract: no arguments or owner/moderator restriction; available to members permitted to use application commands in a guild. Go remains restricted to the selected test guild for migration. The reply is public, with no intro text, the same color and five inline fields. No state changes, external lookups, background work or command-specific cleanup.
- `Uptime` is elapsed bot-process time including login, truncated to hours/minutes; it does not reset at 24 hours. `Servers` counts the bot's cached guilds, not members or commands. `Runtime` reports the executing language/version; `OS` reports the container's platform/architecture; `Project` links to the repository.
- No production-code change needed for these semantics. Retained the existing `Sakamoto-Go` title to identify the port, the real Go runtime, and Go platform spelling (`linux · arm64` rather than Python's `Linux · aarch64`). No metrics added. Shared command transport-error handling is outside this review; no Discord failure was induced.
- Focused Python test passed using `PIPENV_DONT_LOAD_ENV=1 pipenv run pytest -q tests/test_ui_polish.py::test_info_preserves_details_without_intro_copy`; those Python files match the pinned SHA. Go tests now check the full public embed and actual runtime/platform, plus uptime at minute/hour boundaries and beyond 24 hours. `gofmt`, `go test -count=1 ./...`, and `go vet ./...` passed in the offline ARM64 toolchain container. No new shared state or goroutines; no additional race test required.
- The text-only development container registered `/info` in guild `1356701592157556987` and became ready at 20:16:55 UTC. Inspected runtime: `linux/arm64`, user `65534:65534`. The user returned the actual embed without a private-response marker: `Uptime: 0h 0m`, `Servers: 1`, `Runtime: Go 1.27.5`, `OS: linux · arm64`, and the repository link. Public visibility is also asserted through the command entry-point test (no ephemeral flag). Offline checks used the cached Go 1.27.4 toolchain; the rebuilt live image reported 1.27.5.
- SIGTERM closed the development container at 20:18:26 UTC with exit code 0. No migration containers or network remain; caches retained. Only tests/docs changed, with no voice work or push.

## Local voice gate — 2026-12-10 (OPEN)

- Started from `a111355` on `go-migration`. Reused the inherited frame reader, FFmpeg conversion, paced sender and DisGo connection. Removed radio registration/handling from this voice harness; no queue, YouTube or radio port. The text-only default remains unchanged.
- Contract: test guild only; `/sakamoto-go-voice` requires the caller in a regular voice channel and replies privately. One local track at a time; repeated starts are rejected. `/sakamoto-go-voice-stop` requires the same channel and cancels preparation/playback. Cleanup closes voice, releases session ownership and waits on shutdown; stale completion cannot cancel a replacement. No new provider or dependency.
- Extended the five-second fixture limit to 9000 single 20 ms frames, with a 40 MiB WAV cap and bounded preparation/playback timeouts. FFmpeg finishes before buffered playback, so no child process should remain while listening. Real golibdave is retained; instrumentation logs negotiated protocol and the first expanded encrypted frame without keys/audio. Frames wait for DAVE readiness during transitions as well as startup.
- Prepared a 180-second local WAV (looped/trimmed) from [Paul Pitman's Moonlight Sonata Allegretto recording](https://commons.wikimedia.org/wiki/File:Moonlight_Sonata_Allegretto.ogg), listed as public domain. `/tmp/sakamoto-voice-check/allegretto-180s.wav`, SHA256 `6e528d8cb1dcd8e08f605484f8b07e385472957f74f0ed09b548386d56f3c530`. Nothing is streamed from Wikimedia during playback.
- The first real invocation failed before joining: FFmpeg emitted 9001 packets and the bound rejected it. A full-length WAV regression reproduced the failure. Reserving one input packet via `-t 179.98` produced exactly 9000 packets (measured with ffprobe) and fixed the regression; reducing `-frames:a` alone did not fix it. This was in the Go harness; no Python bug was identified.
- Offline ARM64/Go 1.27.5: `gofmt`, default `go test`/`go vet`, tagged `go test`/`go vet -tags voicesmoke,daveprobe`, and `go test -race -tags voicesmoke,daveprobe` passed after the correction, including FFmpeg. Tests cover overlap, wrong-channel stop, cancellation, stale completion and shutdown cleanup. Fixed the test-image fixture inclusion and library search path; `go mod verify` reported all dependencies intact. These are preparation checks, not proof of audible DAVE or recovery.
- Live ARM64/native DAVE: at 20:35:47 UTC the bot negotiated protocol 1 and golibdave expanded a real 432-byte Opus frame to 444 bytes. The user heard the piano. That attempt ended at 20:36:01 with `failed to encrypt packet: missing key ratchet`; its cause is unresolved, so this is not a clean sustained-playback pass.
- The user's next start negotiated DAVE at 20:36:18. Progress reached 3000 frames at 60.045 seconds and 4000 at 80.041 seconds. The only process was `sakamoto-go`, with one connected voice UDP socket and no FFmpeg child during playback; the real libdave shared library was mapped.
- Cut only `sakamoto-go-migration` off its Compose network from 20:37:39 to 20:37:47, with restoration protected by a shell trap. No user rejoin or new command during the interruption. The first failed UDP write returned `network is unreachable`; the inherited sender returns that error, closes voice and ends the session rather than holding/retrying the frame. The user confirmed audio cut and the bot disconnected without the user leaving. Restoring the network did not restart playback. No duplicate playback appeared; recovery itself was not achieved. The deferred command-result update also failed while offline.
- After failure the manager reported `connection_removed=true`, the voice UDP socket disappeared, and only the bot process remained. A separate manual start at 20:38:28 was explicitly a cleanup/overlap test, not recovery. The user confirmed the private `A voice test is already running.` response when starting again during that playback.
- The user then invoked `/sakamoto-go-voice-stop`: at 20:40:28 the sender cancelled, logged `connection_removed=true`/zero active players, and the voice UDP socket disappeared. Only the bot process remained; no FFmpeg child. This separate run had sent 5500 frames over 110.162 seconds before stopping. SIGTERM stopped the container at 20:41:17 with exit code 0; its Compose network was removed. Images/download caches and the local test track were retained.
- Raw live log: `/tmp/sakamoto-voice-check/voice-run.log`, SHA256 `aaca27129769740a1d7fc0c04a0a87b9c0c06ee799cc88f13c2fe4315cdc1fd2` (captured before final container shutdown). `main`, Python files, production deployment/credentials and the user's skill content are unchanged; HEAD remains `a111355` and all voice changes are uncommitted.
- The voice gate stays OPEN; queue/YouTube/radio remain blocked. This initial session made no commit because authorization was conditional on the live gate passing. The subsequent instruction authorizes small tested local commits and independent migration slices while retaining explicit live-validation gaps. No plaintext bypass was added.

## Autonomous migration continuation

- Latest instruction authorizes local commits per tested slice, no repeated human test requests, and continuing independent work when voice blocks. First inspect `/play` URL and `/stop`; queue/search/skip remain dependent on a working basic voice path. Register in the selected development guild only; simulate moderation effects rather than affecting other members.
- Saved the previously tested native harness as `63d47f1`; voice acceptance remains OPEN. This supersedes the earlier conditional no-commit instruction, not the failed live evidence.

### Direct URL / stop preview

- Read pinned `music.py` play/stop, `_audio_engine.py` channel checks/disconnect and their focused tests before implementation. Success remains public; preflight/source failures are private; no owner/moderator restriction. Stop requires the active channel and waits for cleanup. A delayed stop checks the original session identity and cannot cancel a replacement; stop during HTTP loading prevents a late join.
- Reused the inherited HTTP-to-FFmpeg-to-Opus path by extracting it from radio into `voice_stream.go`, and moved the existing public-address dial/redirect guard into `audio_http.go`. Existing radio tests still exercise the shared path; radio is not registered. FFmpeg only receives bytes, not URLs; HTTP, stream watchdog and process lifetime follow cancellation.
- Deliberate partial scope: direct HTTP(S) MP3/AAC/Ogg/FLAC/WAV only. No queue, extractor/search, Stage support or invented duration/title metadata: the filename is the fallback display title. Busy playback is rejected until the queue slice. Python's full source resolver and playlist/control/cache behavior stay pending.
- Automated ARM64/Go 1.27.5: default tests/vet plus native tagged tests/vet/race passed. Tests include command-entry preflight visibility, ordinary-member fixtures, channel conflicts, real local HTTP+FFmpeg streaming with simulated voice, stop during loading, and stale-stop protection. No claim of real slash-command playback; that is blocked by the open voice gate and pending human listening. Continue with independent features rather than queue/search/skip.

### Help

- Read pinned `general/help.py` and its `test_bot.py`/`test_ui_polish.py` cases immediately before porting. No privileged role required. Overview is public, 5 top-level commands/page; details and unknown-command/other-user errors are private. Usage, nested subcommands and autocomplete come from the actual registered metadata. Only the requester moves pages; concurrent clicks are serialized; 180-second expiry disables buttons and releases the view; shutdown stops timers.
- Kept startup in `main.go` and moved the already-validated info/reply code into `info.go` unchanged. Added `help.go`; no command hierarchy copied from Python. Default tests/vet/race passed including nested usage, omission of redundant usage, pagination ownership/concurrency and disabled expired buttons. Real Discord button flow/timeout remains U pending, not inferred from mocks.

### Social redirects

- Read pinned `community/redirect.py`; no dedicated Python redirect tests existed. Generated 35 fixtures by running that exact module and discord.py's Markdown escaping through Pipenv without loading `.env`. Go matches all HTTP/HTTPS/www host mappings and preserves URL underscores while escaping surrounding Markdown. Default tests/vet/race pass.
- Listener ignores bots, DMs and other guilds; messages are public and suppress all mentions. Message Content intent matches Python's runtime requirement. No network request is made for source URLs; only rewritten text is posted. Root cancellation bounds sends and stops workers.
- Python can produce an outbound message over Discord's limit after escaping an otherwise legal incoming message. Go splits escaped output on UTF-16-safe boundaries instead of copying that HTTP failure; tests retain all content and bound every chunk. A URL exactly crossing a chunk boundary is not guaranteed to remain clickable. Real listener behavior/intent availability remain pending, separately from parity fixtures.
- Real ARM64 text startup at 21:05:57 UTC accepted the combined Message Content/Guild Messages intents and registered `/help`; no 4014 intent error. This proves configuration/registration, not a human-authored redirect or slash/button interaction.

### Clear

- Read pinned `moderation/clear.py`, `_delete_messages`, and defensive permission/partial-error tests. Caller needs Manage Messages; bot needs View Channel, Read Message History and Manage Messages (Administrator implies them). Default 1, range 1–100, text/news/thread channels; all responses private. A user filter scans history until enough deletable messages from that user are found; use SDK's equivalent deletability predicate.
- Real API calls are behind a three-method boundary used by simulations. Recent messages bulk-delete only when at least two; single/older-than-14-day messages delete individually. Partial failure never reports full success. A cancellation/10-minute ceiling bounds scans; root cancellation stops work. Mentions are suppressed.
- Default tests/vet/race passed using simulated histories/deletions: missing permissions, 100-message pagination, system-message exclusion, old/recent split, partial failure, amount validation and cancellation before side effects. No Discord messages were deleted. Human moderation effects are intentionally not used as migration tests.

### Owner shutdown and sync

- Read pinned `core/shutdown.py`, `core/sync.py`, shared owner helper and owner-permission tests. Verified discord.py's owner rule: single app owner, or team admin/developer; guild administrators and read-only team members are not bot owners. Successful owner lookup is cached/coalesced, failures retry later. Default tests/vet/race pass with simulated application metadata and command-sync API.
- Replies remain private. `/shutdown` uses the bot's real cached name and cancels the same lifecycle as SIGTERM only after acknowledgement succeeds. `/sync` has no global REST path: it replaces commands only for the selected test guild; this deliberate restriction follows the migration authorization. Real command invocation remains U pending; neither owner command was invoked against Discord during tests.

## Remaining gates

- The base and `/info` are accepted. The voice gate above is open; other features remain unchecked. Permission overrides configured externally in Discord were not exercised; the voice network-outage failure is recorded above.
- The base and `/info` validations did not exercise native voice. The subsequent local voice gate is recorded separately above; it does not authorize music/provider expansion.
- Audible native DAVE and a sustained send are demonstrated, but automatic recovery and the earlier key-ratchet failure prevent voice acceptance. Do not expand music until the complete gate passes.
- No Python module audit or bug inventory in this slice. Inspect each feature and its tests immediately before porting it.
