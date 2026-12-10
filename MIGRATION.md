# Sakamoto: Python → Go

- Python behavior reference: local `main` at `5d1039043b9af082cbcb14f169cab223f788e858`.
- Starting implementation: local `go-dot` at `682e9cf169d866251b6b6ca30899b6fc909ab0e6`.
- Working branch: `go-migration`, initially at the Go SHA above. Local milestone commit authorized; no push.
- Current checkout: `/home/taichums/projects/Sakamoto`. Initial validation used `/tmp/sakamoto-go-migration`; the user's uncommitted skill edit remains excluded. These are local SHAs, without a remote refresh.

## Acceptance

Before each slice, capture the pinned Python contract: inputs, visibility, permissions, responses/errors, state, and cleanup. Accept it only after focused tests, `gofmt`, `go test`, `go vet`, race checks where relevant, and the required real Discord/ARM64 verification pass. Describe intentional differences and Python bugs in the notes. Do not start the next slice with a failed or missing gate.

Base contract: `/sakamoto-go` takes no arguments and privately replies `Sakamoto-Go is online.` to members allowed to use application commands in the selected test guild; it adds no owner/moderator restriction. DMs, other guilds and unknown commands are ignored. Missing/invalid configuration fails without registering commands; an ambiguous guild list requires explicit selection. Discord response failures propagate to the warning log. This is a new migration probe, not a Python command port. SIGINT/SIGTERM close the Discord client with a five-second timeout; the foreground container is removed. Guild command registrations remain and are upserted on restart.

## Checklist

Every unchecked item is unaccepted; inherited experiments do not count as migrated.

- [x] **Base:** development login; guild-only registration; `/sakamoto-go` replies privately; clean shutdown in Linux ARM64. Accepted 2026-12-10: real Discord reply confirmed by the user and API-success log; SIGTERM and Ctrl-C exited 0; restart reconnected.
- [ ] `/info`: public project/uptime/runtime/platform embed. Inherited implementation; parity and real response pending.
- [ ] `/help`: available commands and command details.
- [ ] Core operations: owner-only `/load`, `/unload`, `/reload`, `/shutdown`, `/sync`; preserve operational purpose with Go-appropriate implementation.
- [ ] `/analytics`: owner-only aggregate command outcomes.
- [ ] Social redirects: supported frontends, safe mentions, bot/DM exclusions.
- [ ] `/lobby set` and Temporary Lobby creation/ownership/empty-room cleanup.
- [ ] `/clear`: caller/bot permissions, 1–100 messages, optional member, honest failures.
- [ ] Honeypot configuration, softban, post cleanup, optional log.
- [ ] Voice Votekick, Temporary Rejoin Ban and restart-safe cleanup.
- [ ] AniList: anime/manga/character/user, rankings, link-only weekly, caches and API errors.
- [ ] Steam: account link and joinable-game lobby; optional-token isolation.
- [ ] **Voice prerequisite:** sustained local track with real DAVE on ARM64; interrupted connection recovers without duplicate playback; stop cleans processes and connection. Inherited short voice tests are insufficient.
- [ ] Music: `/play`, `/queue`, `/skip`, `/stop`; per-guild session, validation, caching, expiry, cancellation and FFmpeg cleanup. Blocked by voice prerequisite.
- [ ] Radio Garden search/autocomplete/random station with shared voice behavior. Inherited experiment; blocked by voice prerequisite.
- [ ] Persistence migration/rollback and production deployment, only after feature acceptance and explicit authorization.

Next candidate after base acceptance: `/info`, comparing its existing Go implementation with the pinned Python code/tests before changing it.
