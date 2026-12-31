# Sakamoto: Python → Go

- Python behavior reference: `origin/main` at `9061eb8aa03ed27663003efabfa38fbb90c08d16` (2026-12-31). Existing fixtures were generated at `5d1039043b9af082cbcb14f169cab223f788e858`. The command definitions are unchanged.
- Starting implementation: local `go-dot` at `682e9cf169d866251b6b6ca30899b6fc909ab0e6`.
- Working branch: `go-migration`, initially at the Go SHA above. Publication authorized only on this branch. No merge or production rollout.
- Last verified build [fbe2e67](https://github.com/taichikuji/Sakamoto/commit/fbe2e67). The [native CI matrix](https://github.com/taichikuji/Sakamoto/actions/runs/52927984477) passed on ARM64 and AMD64.

## Runtime scope and acceptance, 2026-12-31

Only the full build with --production can write global commands. No guild selection is required. The default development mode only replaces the selected guild catalogue, never globals. This supersedes all historical notes on legacy global cleanup. Owners can synchronize the global tree and the invoking guild's empty local tree as in Python. Moderation uses guild permissions, saved configuration and role checks in production. Development keeps its explicit destructive-action opt-in.

**Automated**. Compared all 19 commands and 33 help details with a fresh export from 9061eb8 using dummy credentials. Contexts are guild-only. DisGo REST requests went to a local test server. Per-guild voice slots, rapid rejoin during cleanup, stale callbacks, lobby reservations and cleanup were tested locally. Neither live global registration nor production deployment was attempted.

**Pending live checks**. Use only a separate development application, disposable data and consenting test accounts. The authorized server had three regular voice channels and zero Stage channels at inspection. No development Steam key was configured.

1. Ask a moderator to create and start a temporary Stage with a listener. Run /play with an authorized spoken recording, grant the bot speaker status, check audible audio and /stop. No automatic speaker elevation.
2. Provide SAKAMOTO_GO_STEAM_TOKEN to the development launcher, run /steam link steam_identifier:<test SteamID64>, restart and use /steam lobby in a joinable game. Check a second account cannot read another user's link.
3. In a disposable guild only, set SAKAMOTO_GO_GUILD_ID and SAKAMOTO_GO_MODERATION_GUILD_ID to that same guild. Verify a non-moderator is denied and a moderator can /clear amount:1 on a disposable message. Set /honeypot log set channel:#staff and /honeypot set channel:#trap. Use only a consenting disposable member with no valuable message history. The softban removes up to one hour of guild messages. Confirm unban and logging, then clear both settings. Test /votekick member:@test with eligible voters, disconnection and restoration after 60 seconds. Unset the moderation override afterward.
4. Use /lobby set channel:<generator>, join, lock, rename, unlock, leave and verify cleanup. Check /help, /analytics, /anilist anime, a social link, owner /reload extension:integrations.anilist, /sync and /shutdown. Repeat permission denials as a non-owner. Test two independent guilds only after separate authorization for a multi-server bot. Never enable production mode on Yui.
## Human Discord acceptance, 2026-12-31

The maintainer and Mimitchi reported these results on Yui with the ARM64 candidate at checkpoint 4980edf, Go 1.27.5. This is participant evidence, separate from CI, simulated transports and the earlier unattended timeout.

- Startup, 18 slash commands, /info and /play worked. Audible DAVE protocol 1 via golibdave, 11,500 frames at 3:50 of a 3:52 track (50 fps), no reported errors.
- Queue, automatic advances (774 and 820 ms), skip (460 ms), pause/resume, shuffle and stop/disconnect passed. Both radio balloon and search worked with autocomplete and audible playback.
- After eight seconds disconnected from Docker networking, radio resumed in 8.1 s and a finite track in 8.06 s. Participants confirmed audible automatic recovery without a command or rejoin. They reported “Voice frame sending resumed”, active_players=1 and dave_ready=true.
- Retain these results unless a related regression warrants retesting. They do not establish Stage behavior, long sessions, independent failures of source and voice, Steam, moderation or simultaneous playback across guilds.

## Current verification boundary (2026-12-31)

The following summary supersedes historical checkpoints below. The gateway check exercises Discord login and reconnection separately from DAVE. Keep Python until the live parity and rollback gates pass. See MIGRATION-NOTES.md for measurements.

| Area | Evidence | Still open |
| --- | --- | --- |
| Python | All 45 tests passed with locked dependencies at 9061eb8 | Keep as reference |
| Commands | 19 of 19 command registrations and 33 of 33 private help details matched in production mode. Development keeps a guild-only /sync. The candidate registered 18 commands on Yui without Steam or probes. | Actual interactions, owner reload, Steam key, moderation and room lifecycle |
| Audio | Native and race suites passed with FFmpeg and libdave, including AES-128 identity keys, HLS maps, interrupted HTTP, queue and session ownership. Real autocomplete, 50-entry playlist metadata, Opus URL, search with large translated captions and Radio Garden metadata passed. | Stage, multiple simultaneous guilds and long sessions. SAMPLE-AES and DRM are unsupported |
| Lifecycle and storage | Compiled modules reload with rollback on setup failure. Snapshot from Python schema, WAL recovery, overwrite refusal and reverse read tested. | Synthetic Docker rehearsal passed. Live source changes require rebuilding. Production cutover remains out of scope. |
| Packaging | Candidate and text images built from a clean clone. Linux ARM64 and AMD64 CI passed. Both full bots started and stopped in Discord. The candidate recovered its live gateway connection under the same PID. | Full playback benchmark and long-run stability |

## Acceptance

Before each slice, capture the pinned Python contract: inputs, visibility, permissions, responses/errors, state, and cleanup. Accept it only after focused tests, `gofmt`, `go test`, `go vet`, race checks where relevant, and the required real Discord/ARM64 verification pass. Describe intentional differences and Python bugs in the notes. Per the latest instruction, missing voice validation blocks dependent audio features only: continue independent slices and commit tested work locally. Never equate tests, registration or simulations with real user validation.

The final cutover must be transparent: preserve names/aliases, option names, defaults, autocomplete, permissions, visibility, text, embeds, buttons and failure behavior. Each command needs a pinned-Python payload/output comparison plus its applicable runtime checks. Only truly variable values (for example uptime) may be normalized. A preview, missing option, unresolved difference or test-only result is not equivalent. Experience changes and unavoidable differences require explicit approval; none is approved by being listed here. Test-only `/sakamoto-go*` and `Sakamoto-Go` branding must not reach production. Keep Python and rollback available; removal is conditional on confirmed parity and deployment remains unauthorized.

Base contract: `/sakamoto-go` takes no arguments and privately replies `Sakamoto-Go is online.` to members allowed to use application commands in the selected test guild; it adds no owner/moderator restriction. DMs, other guilds and unknown commands are ignored. Missing/invalid configuration fails without registering commands; an ambiguous guild list requires explicit selection. Discord response failures propagate to the warning log. This is a new migration probe, not a Python command port. SIGINT/SIGTERM cancel and await owned work before closing the client (five-second client timeout); the foreground container is removed. Startup replaces only this development app's selected-guild catalogue in one request, including removal of stale experiments; global commands are untouched.

## Checklist

Validation is tracked separately: **T** = automated tests, **D** = actual Discord behavior, **U** = human confirmation still required. Registration alone is not D. Unchecked features are not production accepted.

| Slice | T | D | U / blocker |
| --- | --- | --- | --- |
| Base, `/info` | pass; original payload compared with truthful Go runtime | public original title/five fields/native OS verified in the user's 2026-12-12 capture | accepted on Linux ARM64 |
| Local DAVE harness | pass incl. race/native; bounded network/rekey retry and synchronized upstream gateway pinned | sustained encrypted piano, automatic eight-second network recovery, duplicate rejection and explicit stop confirmed; resources removed; instrumented gateway shutdown clean | prerequisite accepted for music work; fresh-session/long-outage recovery and production load still unverified |
| `/play query:<URL or search>`, `/stop` | original registration/options/autocomplete, pinned metadata/replies and suggestion outputs match; cancellation/cache/cleanup/race pass; actual URL/search provider audio exceeds 60 s on ARM64; real suggestions return five choices | Human pass for /play, stop and finite-track recovery | Stage, isolated source failure and long sessions pending |
| `/queue`, `/skip`, four live controls | original command/embed/button payloads, native single-connection progression, 50-entry concurrency, default/bounded skip, 16-second pause/resume, card edits/expiry and stale-callback cleanup pass | Human pass for queue, skip, automatic advance and four controls | Cross-channel permission tests pending |
| URL playlists | source reply/capacity fixtures, concurrent shared-session admission, unavailable entries, all-failure cleanup and race pass; actual channel/videos extraction returns 50 entries and first source metadata | no audible playlist or slash invocation yet | combined playlist case below; first-unavailable false-failure bug fix is explicitly documented; Stage/HLS/non-resumable-source recovery remain open |
| `/radio search`, `/radio balloon` | full pinned registration and callback replies, autocomplete, shared music/radio progression, cancellation and native race pass; actual Garden-resolved source streams 65 s / 3,251 frames; real random metadata/redirect passes | Human pass for both radio commands, autocomplete and recovery | Longer sessions pending |
| Resumable HTTP source interruption | real HTTP socket cut resumes at byte 33,299; all 401 Opus packets match uninterrupted playback; ignored/changed ranges reject replay; bounded retry/cancel/finite chunked EOF and native race pass | no real `/play` interruption in Discord yet | source failure is distinct from Discord voice failure; HLS and non-resumable/live-source recovery stay open |
| Bot voice move/disconnect | occupied-channel moves retain the run/queue; fresh cache + run identity protect stale events; old/new-channel controls, pending-request recheck and move/cleanup concurrency pass | not moved live in Discord | exact move/disconnect cases below; audible SDK transport/DAVE recovery on a move remains U |
| `/help` | 9 pinned-Python callback outputs (complete embeds/text/visibility), defaults, nested usage, owner checks, pagination/concurrency/expiry pass | public overview and disabled expired buttons visible in user's capture | page navigation, private details and other-user refusal still need explicit confirmation |
| Social redirects | 77 Python-generated rewrite/Markdown cases (42 Unicode whitespace regressions), Unicode message limits, race pass | pending real message | bot/DM exclusions and no mentions; Message Content intent required |
| `/clear` | pinned command + 7 private replies/8 permission cases, undeletable-message filtering, age split, cancellation and partial failure simulations pass | destructive actions intentionally not run | no approval needed to continue; moderator UI/role checks remain U |
| `/shutdown`, `/sync` | owner/team checks, mention parser; global and guild wire payloads, repeat sync, failure and scope guards pass | user confirms real private `/sync` response; instrumented SIGTERM shutdown pass | command registration stays guild-only; legacy removal is disabled; production global registration and `/shutdown` invocation pending |
| `/analytics`, SQLite development state | 4 complete pinned report embeds + guild-only registration, persistence/restart, 90-day UTC retention, concurrent recording/dedup and privacy schema pass | pending real report | owner-only report; no production DB was opened |
| `/anilist anime`, `manga`, `character`, `user`, `top`, `weekly` | pinned registration + 15 embeds/6 descriptions; caches, autocomplete, filters, ownership/expiry and race pass; original public interaction retained | user confirms anime autocomplete/results, no-results without deleted header, top ranking and both page buttons | manga/character/user/weekly, ownership/expiry, filters and provider failures not all verified live; all six commands not yet accepted |
| `/steam link`, `/steam lobby` | pinned command/error/resolve/lobby/Markdown fixtures; private/public entry points, SQLite relink/restart/concurrency and optional secret wiring pass | not invoked | explicit development Steam key + real account/joinable game required; source-bug differences recorded |
| `/honeypot set`, `/honeypot log set`, message listener | source registration, 9 config replies/13 action outcomes, overwrite/role checks, restart, duplicate/race and compensating-unban tests pass | no real UI invocation yet; destructive actions always simulated | configuration/UI/log validation pending; simulation is not accepted moderation parity |
| `/lobby set`, room lifecycle and controls | pinned registration/replies/create payload/embed/buttons/modal/overwrite states; SQLite restart, duplicate joins, stale cleanup, cache-ready reconciliation, ownership, private component/modal entry points, cancellation/race pass | no real UI or room invocation yet | actual generator join/move/empty cleanup, lock/unlock/rename and restart UI pending; reliability differences documented |
| Voice Votekick and Temporary Rejoin Ban | pinned registration/cards/rejections/quorums; slash/component simulations, inactivity/stale timers, once-only outcomes, ready/retry/restart cleanup and race pass | actual ARM64 startup/registration/schema/stop pass; no human vote | real UI/role/channel checks pending; disconnect/permissions are explicitly simulated |
| Existing Python SQLite data | seven original table definitions, synthetic large IDs, settings, links, statistics and pending cleanup read correctly; Go writes remain readable; untouched rollback copy verified by hash; tests/race pass | no deployment database opened | synthetic candidate startup and Python readback passed, actual cutover pending; old Temporary Lobbies lack persisted owners |

Every unchecked item is unaccepted; inherited experiments do not count as migrated.

- [ ] **Follow-up base/music review, after the current functional task:** compare current code with official Discord documentation, the installed DisGo version and pinned Python behavior. DiscordGo examples are references only; retain DisGo and the current architecture unless a concrete, verified minimal fix warrants otherwise. Review timely acknowledgements/defer and response visibility, necessary intents/cache/command scope, graceful voice/FFmpeg/yt-dlp shutdown, and source interruption versus Discord voice interruption. CPU/RAM savings cannot justify worse stability or UX. Preserve regressions and keep diagnostics/test-only files out of the production image; no example-driven dependencies or package moves. Report verified improvements, justified non-changes and live gaps separately.
- [ ] **Real-provider recovery remains a separate gate:** the accepted local-piano smoke test does not prove `/play` recovery. Before the combined test batch, add exact commands/preparation for interrupting only the development source path and only the development Discord voice path during actual provider playback. Require the documented source behavior, audible voice recovery without another command/rejoin, one player, and complete process/connection cleanup. These provider-specific Discord outcomes are still unverified; do not touch production or wait to continue independent work.
- [ ] **Separate structural refactor, after base/music stability:** inspect current dependencies before moving `go/`; keep startup/wiring in `cmd/sakamoto`, group code by actual functionality and keep tests alongside it. Music, voice, AniList, lobby and storage are candidate boundaries, not a required package tree. Keep small commands together where useful; no generic utils package, per-command packages, import-cycle interfaces or broad exports just to move code. Move test-only audio into the appropriate `testdata/`, retaining all regressions. Preserve logic, dependencies, SQLite schema and visible behavior; work only on `go-migration`.
- [ ] **Refactor deployment verification:** review build tags so real Discord Voice, DAVE and FFmpeg remain in the final voice image; exclude test samples/files and diagnostic commands. Update affected Docker/Compose/CI/script paths, run `go test ./...`, `go vet ./...` and applicable `go test -race ./...`, build the real Linux ARM64 voice image and verify dev-config startup. Add any remaining Discord cases here with preparation/commands/expected results; continue independent work without waiting. Report the resulting tree, checks and live gaps separately from the functional migration.
- [ ] Button responsiveness: Python still feels faster to the user on the normal Go build. Five real response calls measured 411–717 ms, with 0–1 µs page-lock waits; cause unproven. Deferred by the user in favor of music/radio; temporary timing logs removed.

Pending reasons: the basic voice prerequisite now passes; URLs, search and autocomplete pass provider checks and participants verified audible playback. Queue, skip and controls passed human Discord checks. Playlists pass source-derived/native tests and a real extraction check but await Discord playback. Resumable HTTP cuts now pass byte/packet comparison and cancellation tests. Stage admission, HLS and interrupted live radio have native tests. Finite streams without safe resume fail on interruption; normal playback and radio recovery passed human checks. AniList, Steam, lobbies, honeypot, Voice Votekick, aggregate analytics and retained owner operations keep their T/D/U status. Hot-code loading is the explicitly approved exception below. Steam live checks additionally need its optional API token. Database/deployment migration remains separate from development code and cannot touch production under this authorization. Controls, events and jobs in the source inventory inherit their module's status until explicitly verified.

### Historical Discord test matrix — consult the human acceptance record above before repeating cases

Only development app Yui in guild `1356701592157556987`, native Linux ARM64. Do not start a second client with its token. These are instructions for a later combined batch, not a request to test now; retain the already-passed local DAVE gate without repeating it.

| Case / exact command | Preparation | Expected visible result | Still unverified |
| --- | --- | --- | --- |
| URL playback: `/play query:https://www.youtube.com/watch?v=3tpGH3dsvAQ`, then `/stop` | Join regular channel `vc`; no active audio; listen at least 60 s before stopping | Public original now-playing text with extracted title/duration; continuous audible playback; public `:stop_button: Stopped and disconnected.` and Yui leaves | Actual slash interaction, sound and stop; inspect connection, FFmpeg/extractor exit and no second player alongside the report |
| Transcode: `/play query:https://upload.wikimedia.org/wikipedia/commons/f/f5/Moonlight_Sonata_Allegretto.ogg`, then `/stop` | Same channel; first session stopped; listen at least 60 s | Public metadata announcement, piano audible continuously, no invented duration; stop leaves cleanly | Real Discord non-copy audio and cleanup; HTTP/FFmpeg itself passed 65 s |
| Search: `/play query:Build a web server with Go golang`, then `/stop` | In `vc`, no active session; listen at least 60 s | First resolved YouTube result plays, original public title/duration announcement, clean stop | Actual slash search and sound; real extraction/FFmpeg already passed 65 s / 3,251 frames |
| Autocomplete: type `/play query:jazz piano` without submitting | In a text channel of the test guild; also try a one-character query | Up to five suggestions (100 characters each); one character gives none; selecting a suggestion can be played | Real Discord autocomplete/selection; source-generated cases and actual suggestion API already pass |
| Admission: `/play query:https://www.youtube.com/watch?v=3tpGH3dsvAQ` and `/stop` | Outside voice; later use `/stop` from another voice channel while music is active | Private original voice-required / same-channel error; active playback unaffected | Real cache/permission/visibility behavior; automated cases already pass |
| Failure: `/play query:https://example.com/sakamoto-missing-audio` | In `vc`, no active session | Public `:x: Failed to retrieve audio.` in the original response, without deleted-reference header or a permanent thinking state | Actual provider failure interaction and absence of resources afterward |
| Stop loading: `/play query:https://www.youtube.com/watch?v=3tpGH3dsvAQ`, immediately `/stop`, then repeat `/play` | In `vc`; use a cold lookup or restart only the dev bot first | Stop cancels loading, no late join/playback; both responses resolve; next play can start | Discord timing and extractor/FFmpeg/connection cleanup; process-group/entry-point cancellation already passes tests |
| Empty channel: `/play query:https://www.youtube.com/watch?v=3tpGH3dsvAQ` | Begin in `vc`, then everyone except Yui leaves it | Playback ends and Yui leaves; rejoining/repeating `/play` starts one fresh session | Real voice-state dispatch and resources; stale/rejoin and other-guild events already tested |
| Queue/card: `/play query:Build a web server with Go golang`, `/play query:https://upload.wikimedia.org/wikipedia/commons/f/f5/Moonlight_Sonata_Allegretto.ogg`, `/queue` | In `vc`, first track still playing when adding the second | Original public added-to-queue text; public current/Up Next card, four original buttons and real queued count; any guild member can show it | Actual concurrent slash requests, card rendering, queue order and one connection |
| Pause/resume and button Skip: use `Pause / Resume`, wait at least 20 s, resume, then use `Skip` on that `/queue` card | Use the two-track setup above; stay in `vc` | Same card shows Paused, sound pauses and resumes at its position; Skip sends the public receipt and advances to piano without a duplicate player | Audible pause/resume, default button skip, card refresh and uninterrupted next-track startup; native 16-second pause already passes |
| Slash skip/bounds: `/play query:Build a web server with Go golang` twice more, `/queue`, `/skip amount:99`, `/skip amount:2` | In `vc` with a current track plus at least two waiting entries | Invalid skip is private with actual current+queued bound and changes nothing; valid skip publicly says `:track_next: Skipped 2 songs.` and removes the current plus one waiting entry | Actual amount option, visibility, queue count/order and sound; do not infer these from compilation |
| Shuffle and Stop button: queue `/play query:Go concurrency patterns Rob Pike`, `/play query:Go programming interfaces tutorial` and `/play query:Go modules tutorial` after starting `/play query:Build a web server with Go golang`; show `/queue`, use `Shuffle`, then `Stop & disconnect`; finally `/queue` | In the active voice channel; order can occasionally remain the same by chance | Same card retains every queued track after shuffle; stop gives the original public receipt, empties the card and disables its four buttons; Yui leaves and `/queue` is publicly empty | Live control interaction/cleanup and preserved entries; identical tracks alone cannot establish changed order—use different titles for order checking |
| Permissions/expiry: show `/queue`, try a control outside the active voice channel; leave that card untouched for ten minutes | Keep another participant in the playing channel so it does not become empty; move the caller to another voice channel and avoid clicking the card during expiry wait | Private original voice/channel error without controlling audio; after ten minutes of inactivity only that card's buttons disable and its snapshot stays intact | Real roles/cache/visibility and Discord disabled state; expiry logic/stale epochs already pass tests |
| Playlist: `/play query:https://www.youtube.com/@golang/videos`, `/queue`, `/skip`, `/stop` | In `vc`, no active session; repeat once while another track is already playing to exercise queued admission | Original public playlist-start or added-playlist receipt; at most 50 accepted playlist entries, actual waiting count in `/queue`, next playable source starts on skip, stop clears everything | Real slash playlist/partial-capacity UI, audible progression and cleanup. If an initial source is unavailable, the candidate announces the first one that actually starts instead of Python's proven false failure; review this documented bug fix in the combined batch |
| Radio search/selection: `/radio search query:Radio Paradise`, then `/stop`; also type that query without submitting and select a suggestion | In `vc`, no audio; listen at least 60 s; repeat with `/radio search query:RotRqcsC` and `/radio search query:https://radio.garden/listen/radio-paradise/RotRqcsC` | Original public radio receipt and continuous audible broadcast; suggestions contain station IDs; name/ID/URL resolve the selected station; common stop leaves cleanly | Real Discord autocomplete/selection, audibility and all three input forms; API/redirect/65-second source decoding already passed |
| Random radio: `/radio balloon`, `/queue`, `/stop` | In `vc`, no active audio; listen to the chosen actual station for at least 60 s | A real randomly selected Garden station starts, queue shows its actual title and `LIVE`, common stop cleans it up; an offline station gives the original meaningful error without fabricated fallback | Real random-station audio, original card and cleanup; actual random metadata/redirect already passed |
| Shared transition: `/play query:Build a web server with Go golang`, `/radio search query:RotRqcsC`, `/queue`, `/skip`, `/stop` | Same regular voice channel, first music track still playing when requesting radio | Radio is added to the same queue with original `[LIVE]` wording; skip advances to audible radio using one player/connection; common stop empties both kinds of entry | Real music → radio handoff, packet continuity, queue UI and process/voice cleanup |


| Moderator move: `/play query:Build a web server with Go golang`, `/queue`; later `/stop` from the old channel, `/play query:Go concurrency patterns Rob Pike` from the new one; finally use the original card's `Stop & disconnect` | Test guild only. Two regular channels: caller and Yui start in `vc`, a second listener stays in `vc-2`. Move only Yui to `vc-2` using Discord's moderator Move To; do not restart/reinvite it. Caller first stays in `vc`, then follows Yui | Same session/queue remains; listener in `vc-2` hears resumed music without another start command. Old-channel stop privately rejects; after following, new play queues using the same player and the existing card stops it cleanly | Real Discord move event/cache, SDK voice/DAVE continuity, original visibility and no duplicated FFmpeg/player; source-derived/interaction/race cases already pass |
| Forced disconnect: `/play query:Build a web server with Go golang`, `/queue`; disconnect only Yui through Discord; then `/queue` and repeat `/play` | In a regular test voice channel with listeners remaining; perform the moderator disconnect on the development bot only | Bot's session, queue, source and FFmpeg are cleared despite listeners remaining. Queue becomes empty and the next play creates one fresh session | Real forced-disconnect dispatch, connection/process cleanup and fresh playback; offline event and stale-identity checks pass |

Remaining command-specific D/U gaps stay in the table above and inventory below. Add exact radio/playlist/interruption cases here as each implementation is ready; do not mark the module accepted from these URL cases alone. After the combined batch, rerun only failed cases, remove temporary deployment probes, and retain regression tests.

- [x] **Base:** development login; guild-only registration; `/sakamoto-go` replies privately; clean shutdown in Linux ARM64. Accepted 2026-12-10: real Discord reply confirmed by the user and API-success log; SIGTERM and Ctrl-C exited 0; restart reconnected.
- [x] `/info` final equivalence on Linux ARM64: pinned embed/registration comparison plus user's 2026-12-12 public capture confirm original title, five fields, color/project and native OS/machine labels. Runtime truthfully reports Go 1.27.5.
- [ ] `/help`: implemented from registered metadata; 5 commands/page, owner-only Previous/Next, 180-second button expiry, private details/errors and autocomplete. T pass; D/U pending.
- [ ] Verify owner-only runtime load, unload and reload of compiled extensions in the test guild, including independent recovery and failed setup rollback.
- [ ] Core operations retained: owner-only `/shutdown` and `/sync`, with their original visible behavior and normal process lifecycle.
- [ ] After base/music stability, review operational need for a narrowly scoped module switch only if concrete. A music switch, if justified, must reject new starts, cancel pending loads, empty its queue and close voice/audio processes without affecting unrelated commands. No switch implementation or generic framework is authorized by this checklist item.
- [ ] Core detail: `/shutdown` cancels the lifecycle after private acknowledgement. `/sync` registers only in the selected test guild; startup/slash/mention sync remove inherited globals only for the confirmed dev app/guild. Repeated/reappearing globals and failed cleanup are tested. User confirmed the private sync response. Hot-code commands follow the approved exception above.
- [ ] `/analytics`: owner-only private report, actual aggregate outcomes, UTC retention (90 days), default 30/range 1–90, no user/guild IDs. T pass including restart/race; D/U pending.
- [ ] Social redirects: all baseline hosts/prefixes and Python Unicode whitespace semantics implemented; safe mentions and bot/DM/guild exclusions; T pass, D/U pending.
- [ ] Temporary Lobbies: generator configuration, voice-state creation/empty/ghost cleanup and persistent owned controls are implemented and T pass. Real Discord room/button/modal/restart checks and documented source-bug differences remain pending; not production accepted.
- [ ] `/clear`: implemented caller/bot permissions, 1–100/default 1, optional member, bulk recent/individual old messages, honest partial failures. T pass with simulated deletions; D destructive tests intentionally omitted.
- [ ] Honeypot: configuration, permissions, cached SQLite settings, softban/cleanup outcomes and optional log implemented. T pass against pinned outputs; development bans/unbans/deletes remain simulated and logs say SIMULATION. Real configuration UI pending; no user was banned or message deleted.
- [ ] Voice Votekick: command, buttons, inactivity expiry, quorum, once-only outcomes and persistent cleanup/retry implemented. T pass plus real ARM64 startup/schema/stop. Human interaction checks pending; moderation remains simulated, not production accepted.
- [ ] AniList: all six commands implemented; pinned fixtures and real provider requests pass. User confirms anime autocomplete/results, public no-results without a deleted header, top rankings and both page buttons. No-results/provider failures keep Python's actual public response under the delegated decision; blank-query validation and `/weekly` remain private. Other commands, filters, ownership/expiry and provider failures still need their applicable live checks.
- [ ] Steam: account linking and lobby implemented; source payload/output fixtures, isolated persistence and optional-token behavior T pass. Real provider/Discord/account/game checks pending development key; no production credential was used.
- [x] **Local voice prerequisite — PASSED 2026-12-12:** piano exceeded 60 seconds with real DAVE on ARM64; the same player recovered audibly after an eight-second test network cut. User confirmed the existing duplicate rejection and explicit stop without repeating them; voice/UDP/process cleanup was inspected. The instrumented development gateway subsequently stopped cleanly without a race report. This accepts the local-track prerequisite, not providers, long-outage/fresh-session recovery or production capacity. The initial empty-channel probe remains failed evidence.
- [ ] Music: `/play`, `/queue`, `/skip`, `/stop`; per-guild session, validation, caching, expiry, cancellation and FFmpeg cleanup. Voice prerequisite passed; URL preview is not the complete port.
- [ ] Music details found in the baseline: 50 queued entries; playlist partial availability; pending-request reservations; pause/resume/shuffle controls; recheck caller channel/session after lookup; empty-channel disconnect; bounded expiring source cache; refresh stream URL and Opus-copy eligibility together. None is implied by the direct-URL preview.
- [ ] Radio Garden search/autocomplete/random station with shared voice behavior. Inherited experiment; voice prerequisite passed, implementation/parity/live checks pending.
- [ ] Persistence migration/rollback: original schema compatibility tested on synthetic data and a separate backup; no deployment data touched. Resolve legacy room ownership and verify the actual cutover/rollback only after feature acceptance and explicit authorization.

## Source inventory (pinned Python SHA)

Generated from the pinned Python AST; this inventories declarations and hooks without auditing all implementations ahead of their slices. Every module remains in scope. Verification status is recorded above; an inventory entry is not a migration claim.

Command-by-command parity evidence is recorded below. “Pending” never means removed. Detailed option/default/UI cases are added immediately before each port; aliases must also be covered (in particular the mention-prefix hybrid `/sync`). Existing test coverage is evidence for its cases only, not a blanket equivalence claim.

| Module | Slash/hybrid command | Inputs from code | Parity evidence / remaining check |
| --- | --- | --- | --- |
| `audio.music` | `/play` | `query: str` | URL/search candidate: original registration/autocomplete and pinned metadata/now-playing output match. Native real-provider pipeline, suggestions and cancellation pass. Queue/control interaction tests also pass; actual Discord/listening, playlist progression, Stage, HLS and non-resumable-source recovery pending. |
| `audio.music` | `/stop` | `—` | Original public text compared with Python callback; real command-entry cancellation/awaited cleanup tested. Actual Discord stop and shared radio/music behavior pending. |
| `audio.music` | `/queue` | `—` | Original registration, six full embeds and four button payloads compared; public snapshot, pause/resume/shuffle/skip/stop and timer identity wired/tested. Real Discord UI, voice and expiry still pending. |
| `audio.music` | `/skip` | `amount: app_commands.Range[int, 1]` | Original registration/default/minimum compared; public default skip, private bounds, multi-skip state and same-connection progression tested. Actual Discord/audio and all control cases pending. |
| `audio.radio` | `/radio search` | `query: str` | Original group/options/autocomplete and five callback texts compared; actual provider decoding, shared-queue/interaction/cancellation tests pass. Real slash/ID/URL/autocomplete, sound and recovery pending. |
| `audio.radio` | `/radio balloon` | `—` | Original registration and receipt, random selection/limits/transient handling and shared-player tests pass; actual random metadata/redirect passes. Real Discord/random audio and cleanup pending. |
| `community.lobby` | `/lobby set` | `channel: VoiceChannel \| None` | Source registration/private outcomes and creation/control payloads pass; event/component/modal/restart/race simulations pass. Real Discord room/UI/restart pending. |
| `core.analytics` | `/analytics` | `days: app_commands.Range[int, 1, RETENTION_DAYS]` | Four complete pinned-Python embeds (including inline flags and prefix-name sorting), guild-only registration and persistence/race tests; real owner UI pending. |
| `core.loader` | `/load` | `extension: str` | Private owner operation on compiled modules. Verify real responses and resource lifecycle. |
| `core.loader` | `/unload` | `extension: str` | Private owner operation on compiled modules. Verify real responses and resource lifecycle. |
| `core.loader` | `/reload` | `extension: str` | Private owner operation on compiled modules. Verify real responses and resource lifecycle. |
| `core.shutdown` | `/shutdown` | `—` | Owner/team and lifecycle tests; real private acknowledgement/process exit pending. |
| `core.sync` | `/sync` and bot mention `sync` | `—` | Pinned parser corpus, owner/public-prefix/private-slash and guild-only API tests pass; real commands and production global scope pending. |
| `general.help` | `/help` | `command_name: str \| None` | Nine pinned callback outputs match embeds/text/visibility, including defaults; real buttons pending. |
| `general.info` | `/info` | `—` | Pinned full embed and registration match except truthful Go runtime; OS/machine independently checked against native uname. Earlier real public dev reply passed; restored presentation U pending. |
| `integrations.anilist` | `/anilist anime` | `query: str` | Python registration + anime embeds/descriptions/cache tests; real autocomplete/pages and defer decision pending. |
| `integrations.anilist` | `/anilist manga` | `query: str` | Python registration + manga embeds/cache tests; real reply/visibility and defer decision pending. |
| `integrations.anilist` | `/anilist character` | `query: str` | Python registration + character embeds tests; real reply/buttons and defer decision pending. |
| `integrations.anilist` | `/anilist user` | `query: str` | Python registration + user embeds tests; real reply/visibility and defer decision pending. |
| `integrations.anilist` | `/anilist top` | `media_type: str, year: app_commands.Range[int, 1900, 2100] \| None, genre: str \| None, season: str \| None, format: str \| None` | Python registration choices/bounds + filter/Rank tests; real filters/pages and defer decision pending. |
| `integrations.anilist` | `/anilist weekly` | `—` | Python registration + exact private link text entry-point test; real slash reply pending. |
| `integrations.steam` | `/steam link` | `steam_identifier: str` | Pinned registration/eight resolution-help outputs and private entry-point/persistence tests pass; key/account real check pending. |
| `integrations.steam` | `/steam lobby` | `—` | Pinned five lobby outputs/embeds, HTTP errors/Markdown and public entry-point tests pass; actual joinable game pending. |
| `moderation.clear` | `/clear` | `amount: app_commands.Range[int, 1, 100], user: Member \| None` | Pinned command, seven private response texts and eight permission cases match; entry-point/age/filter/cancellation simulations pass. Real moderator UI pending; no real messages deleted. |
| `moderation.honeypot` | `/honeypot set` | `channel: TextChannel \| None` | Source registration/private config replies, overwrite errors, clear/default/restart and race pass; Discord UI pending, destructive actions simulated. |
| `moderation.honeypot` | `/honeypot log set` | `channel: TextChannel \| None` | Source registration/private replies, different-channel invariant and log permissions pass; real config/log UI pending. |
| `moderation.votekick` | `/votekick` | `member: Member` | Pinned command/card/rejection/quorum payloads, ballot/timer/restart/race simulations and real registered schema pass; human UI/channel checks pending, actions simulated. |

| Module | Event/listener | Callback |
| --- | --- | --- |
| `audio._audio_engine` | `on_voice_state_update` | `engine.handle_voice_state_update` |
| `community.lobby` | `on_ready` | `on_ready` |
| `community.lobby` | `on_voice_state_update` | `on_voice_state_update` |
| `community.redirect` | `on_message` | `on_message` |
| `core.analytics` | `on_app_command_completion` | `on_app_command_completion` |
| `core.analytics` | `on_app_command_failure` | `on_app_command_failure` |
| `moderation.honeypot` | `on_message` | `on_message` |

| Module | Background task | Schedule from code |
| --- | --- | --- |
| `core.analytics` | `delete_expired_daily` | `time=time(hour=0, tzinfo=UTC)` |

| Module | Interactive control | Label / purpose |
| --- | --- | --- |
| `extensions.audio.music` | `MusicControls.pause_or_resume` | `'Pause / Resume'` |
| `extensions.audio.music` | `MusicControls.skip` | `'Skip'` |
| `extensions.audio.music` | `MusicControls.shuffle` | `'Shuffle'` |
| `extensions.audio.music` | `MusicControls.stop_playback` | `'Stop & disconnect'` |
| `extensions.community.lobby` | `VoiceControlView.lock_channel` | `'Lock'` |
| `extensions.community.lobby` | `VoiceControlView.unlock_channel` | `'Unlock'` |
| `extensions.community.lobby` | `VoiceControlView.rename_channel` | `'Rename'` |
| `extensions.general.help` | `HelpPages.previous` | `'Previous'` |
| `extensions.general.help` | `HelpPages.next` | `'Next'` |
| `extensions.integrations.anilist` | `AniListPagination.previous_result` | `'Previous'` |
| `extensions.integrations.anilist` | `AniListPagination.next_result` | `'Next'` |
| `extensions.moderation.votekick` | `VotekickView.yes_button` | `'Yes'` |
| `extensions.moderation.votekick` | `VotekickView.no_button` | `'No'` |

| Module | Background scheduling callback | Source call |
| --- | --- | --- |
| `extensions.audio._audio_engine` | `AudioEngine.play_song.after` | `run_coroutine_threadsafe(self.play_next(guild_id, session, playback_id, error), self.bot.loop)` |
| `extensions.audio.music` | `MusicCog.resolve_source` | `create_task(self._lookup_source(query, key, is_url))` |
| `extensions.audio.music` | `MusicCog._expire_sources` | `get_running_loop().call_later(delay, self._expire_sources)` |
| `extensions.moderation.votekick` | `ModerationCog._schedule_unban` | `create_task(self.unban_after_delay(channel_id, member_id, expires_at, previous_connect))` |

Historical lifecycle review (2026-12-13), superseded by the compiled extension loader on 2026-12-30.

| Python hook | Real behavior to retain in Go | Reload-only mechanism excluded |
| --- | --- | --- |
| `main.setup_hook`, extension `setup(bot)` | Shared HTTP lifetime, optional-integration failure isolation, fixed startup command/listener wiring | Scanning/importing/replacing Python modules and adding/removing cogs at runtime |
| `main.close` | Cancel owned work, close HTTP/voice/processes/client and shared DB at process shutdown | Re-running extension setup to replace code |
| `MusicControls.on_timeout` | Disable that queue card's buttons after inactivity; cancel its timer on shutdown | None; this is user-visible behavior |
| `MusicCog.interaction_check` | Guild/input admission and response visibility | No cog or dynamic dispatcher required |
| `MusicCog.cog_unload` | Cancel/wait extraction, prevent cache refill and stop expiry work at shutdown (`musicSources.close`); normal audio cleanup remains mandatory | An unloadable Python cache owner; no reload operation is needed |
| `VoiceControlView.interaction_check` | Lobby owner/voice/permission checks | None |
| `LobbyCog.cog_load` | Initialize/load generator and active-room state; reconcile on readiness | Replacing a cog instance while live |
| `LobbyCog.cog_unload` | Retire owned views/work on shutdown (`lobbyRuntime.close`) | Unregistering/reloading extension code |
| `AnalyticsCog.cog_load` | Initialize SQLite, apply retention, schedule UTC daily maintenance | Per-reload database initialization |
| `AnalyticsCog.cog_unload` | Stop retention work and close DB in the normal process lifecycle | An unload/reload command |
| `HelpPages.interaction_check`, `AniListPagination.interaction_check` | Preserve owner/permission checks and private refusals | None |
| `HelpPages.on_timeout`, `AniListPagination.on_timeout` | Disable only the expired card and release its timer/state | None |
| `SteamCog.cog_load` | Initialize Steam link storage if the optional integration is configured; failure stays isolated | Dynamic extension loading |
| `HoneypotCog.cog_load` | Initialize/load persisted honeypot settings at startup | Reload-driven cache replacement |
| `VotekickView.interaction_check` | Enforce actual channel/participant/target eligibility | None |
| `VotekickView.on_timeout` | Finish/disable the original vote once; preserve cleanup obligations | None |
| `ModerationCog.cog_load` | Restore persisted Temporary Rejoin Bans and schedule/retry required cleanup after readiness | Recreating/reloading a cog |
| `ModerationCog.cog_unload` | Cancel/wait timers and workers on shutdown while retaining persisted cleanup intent | Hot code unloading |
| `SakamotoCommandTree.interaction_check` | Guild/permission gates and visible errors | No replaceable command tree required |

- [ ] Recheck handler lifetimes, resource cancellation and repeated reloads against the compiled extension loader.

Startup presence: the original listening activity `Use /help to view all commands!` is now configured at login/re-identification; Go tests/vet/race pass, Discord profile rendering remains U.

Startup obligations from `main.py`: isolate optional feature initialization failures, preserve shared HTTP-session lifetime, guild-only interaction gate, private unhandled errors and ready presence.
