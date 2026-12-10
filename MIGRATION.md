# Sakamoto: Python → Go

- Python behavior reference: local `main` at `5d1039043b9af082cbcb14f169cab223f788e858`.
- Starting implementation: local `go-dot` at `682e9cf169d866251b6b6ca30899b6fc909ab0e6`.
- Working branch: `go-migration`, initially at the Go SHA above. Local milestone commit authorized; no push.
- Current checkout: `/home/taichums/projects/Sakamoto`. Initial validation used `/tmp/sakamoto-go-migration`; the user's uncommitted skill edit remains excluded. These are local SHAs, without a remote refresh.

## Acceptance

Before each slice, capture the pinned Python contract: inputs, visibility, permissions, responses/errors, state, and cleanup. Accept it only after focused tests, `gofmt`, `go test`, `go vet`, race checks where relevant, and the required real Discord/ARM64 verification pass. Describe intentional differences and Python bugs in the notes. Per the latest instruction, missing voice validation blocks dependent audio features only: continue independent slices and commit tested work locally. Never equate tests, registration or simulations with real user validation.

Base contract: `/sakamoto-go` takes no arguments and privately replies `Sakamoto-Go is online.` to members allowed to use application commands in the selected test guild; it adds no owner/moderator restriction. DMs, other guilds and unknown commands are ignored. Missing/invalid configuration fails without registering commands; an ambiguous guild list requires explicit selection. Discord response failures propagate to the warning log. This is a new migration probe, not a Python command port. SIGINT/SIGTERM close the Discord client with a five-second timeout; the foreground container is removed. Guild command registrations remain and are upserted on restart.

## Checklist

Validation is tracked separately: **T** = automated tests, **D** = actual Discord behavior, **U** = human confirmation still required. Registration alone is not D. Unchecked features are not production accepted.

| Slice | T | D | U / blocker |
| --- | --- | --- | --- |
| Base, `/info` | pass | pass | none for accepted scope |
| Local DAVE harness | pass incl. race/native | sustained/stop/overlap pass; network recovery FAIL | key ratchet and recovery still open |
| `/play query:<direct-audio-URL>`, `/stop` | preflight, HTTP loading cancellation, FFmpeg and race pass | not exercised as slash commands | real playback/stop; Stage, provider URLs and metadata pending |
| `/help` | metadata, nested usage, owner checks, pagination/concurrency/expiry pass | pending real slash/buttons | public overview, private details, other-user button refusal and 180s expiry |
| Social redirects | 35 Python-generated rewrite/Markdown cases, Unicode message limits, race pass | pending real message | bot/DM exclusions and no mentions; Message Content intent required |
| `/clear` | permissions, age split, filter pagination, range/cancellation and partial failure simulations pass | destructive actions intentionally not run | no approval needed to continue; moderator UI/role checks remain U |
| `/shutdown`, `/sync` | owner/team checks, coalescing and test-only sync simulations pass | pending command invocation | owner-only private replies; global sync intentionally disabled during migration |

Every unchecked item is unaccepted; inherited experiments do not count as migrated.

- [x] **Base:** development login; guild-only registration; `/sakamoto-go` replies privately; clean shutdown in Linux ARM64. Accepted 2026-12-10: real Discord reply confirmed by the user and API-success log; SIGTERM and Ctrl-C exited 0; restart reconnected.
- [x] `/info`: public project/uptime/runtime/platform embed, without owner/moderator restrictions. Accepted 2026-12-10: existing implementation retained; focused parity tests and real development-bot response passed in Linux ARM64.
- [ ] `/help`: implemented from registered metadata; 5 commands/page, owner-only Previous/Next, 180-second button expiry, private details/errors and autocomplete. T pass; D/U pending.
- [ ] Core operations: owner-only `/load`, `/unload`, `/reload`, `/shutdown`, `/sync`; preserve operational purpose with Go-appropriate implementation.
- [ ] Core detail: `/shutdown` cancels the shared lifecycle only after its private acknowledgement; `/sync` replaces commands in the selected test guild only. Load/unload/reload lifecycle remains a separate slice.
- [ ] `/analytics`: owner-only aggregate command outcomes.
- [ ] Social redirects: all baseline hosts/prefixes implemented; safe mentions and bot/DM/guild exclusions; T pass, D/U pending.
- [ ] `/lobby set` and Temporary Lobby creation/ownership/empty-room cleanup.
- [ ] `/clear`: implemented caller/bot permissions, 1–100/default 1, optional member, bulk recent/individual old messages, honest partial failures. T pass with simulated deletions; D destructive tests intentionally omitted.
- [ ] Honeypot configuration, softban, post cleanup, optional log.
- [ ] Voice Votekick, Temporary Rejoin Ban and restart-safe cleanup.
- [ ] AniList: anime/manga/character/user, rankings, link-only weekly, caches and API errors.
- [ ] Steam: account link and joinable-game lobby; optional-token isolation.
- [ ] **Voice prerequisite — OPEN:** local piano exceeded 80 seconds with real DAVE on ARM64; live duplicate start was rejected and explicit stop removed voice/processes. An eight-second test-container network cut aborted playback instead of recovering automatically; an earlier `missing key ratchet` cutoff also remains unresolved. Tested harness may be committed under the latest instruction; this does not accept voice.
- [ ] Music: `/play`, `/queue`, `/skip`, `/stop`; per-guild session, validation, caching, expiry, cancellation and FFmpeg cleanup. Blocked by voice prerequisite.
- [ ] Music details found in the baseline: 50 queued entries; playlist partial availability; pending-request reservations; pause/resume/shuffle controls; recheck caller channel/session after lookup; empty-channel disconnect; bounded expiring source cache; refresh stream URL and Opus-copy eligibility together. None is implied by the direct-URL preview.
- [ ] Radio Garden search/autocomplete/random station with shared voice behavior. Inherited experiment; blocked by voice prerequisite.
- [ ] Persistence migration/rollback and production deployment, only after feature acceptance and explicit authorization.
