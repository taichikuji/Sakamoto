# Agent Guide

Inspect the code and tests you will change. Read `CONTEXT.md` for behavior and maintainer decisions, `README.md` for setup or deployment, and `.github/CONTRIBUTING.md` for contribution workflow when relevant.

## Work

- Make the smallest complete change. Avoid unrelated refactors and behavior changes. Add dependencies only when they materially simplify the solution.
- Never expose or commit secrets. Commit or push only when asked.
- Use Pipenv for dependencies and commands (`pipenv sync`, `pipenv run ...`).
- Keep Discord code asynchronous and nonblocking. Reuse the bot's `aiohttp.ClientSession`.
- Keep optional integrations isolated so their failure does not break core slash commands or voice.
- Avoid unnecessary CPU, memory, network, and background work. Stop temporary workers, including Buildx builders, after use; keep caches that reduce expensive requests.

## Code map

- `extensions/core/` holds always-on administration; other extensions live in domain folders. Files beginning with `_` are internal, not extensions.
- For music changes, inspect both `extensions/audio/music.py` and `extensions/audio/_audio_engine.py`. Keep provider and source resolution in `music.py`; keep shared voice, queue, and playback state in `_audio_engine.py`.

## Verify

Run focused tests for changed behavior, including audio tests for music or audio changes. Run the full suite for changes that affect shared behavior.

## Go migration

- Work on `go-migration`; keep Python `main`, production deployment, credentials, and data untouched. Do not mix changes from another worktree. Commit or push only when asked.
- Use `MIGRATION.md` for pinned source SHAs, acceptance criteria, and progress; record decisions, results, blockers, and Python bugs in `MIGRATION-NOTES.md`.
- Before each slice, read only its Python implementation and tests at the pinned baseline. Define inputs, replies and visibility, permissions, errors, state, and cleanup before porting. Document known bugs instead of copying them.
- Preserve the visible command contract, including aliases, option defaults, autocomplete, text, embeds and buttons. Record per-command Python/Go payload or output comparisons; previews and unapproved experience differences are not equivalent. Keep test branding separate, report the real runtime, and retain Python/rollback until deployment is validated.
- Reuse working Go code and DisGo. Keep optional integrations isolated; add no architecture or dependencies for future slices.
- Use only the development token and selected test guild. Never register global commands during migration. The default container is text-only; inherited voice/radio experiments are not proof of parity.
- From `go/`, run `gofmt -w` on changed Go files, `go test ./...`, and `go vet ./...`. Run `go test -race ./...` for shared-state changes. For native voice checks, also run `CGO_ENABLED=1 go test -tags voicesmoke,daveprobe ./...` as documented in `go/README.md`.
- Validate startup, an actual command, and clean shutdown in Linux ARM64 with Discord before accepting the base. A missing gate blocks its dependents, not unrelated slices. Track tests, real Discord checks and human validation separately; never label a test-only slice production-accepted.
- Before queue/YouTube work, prove sustained local-track playback with real DAVE in Discord on ARM64, recovery after connection loss without a duplicate player, and process/connection cleanup on stop. A beep, mocks, or cross-compilation do not pass this gate.
- Every background operation needs cancellation and an exit path; stale callbacks must not affect a replacement session. Verify concurrency when a slice introduces shared state.
