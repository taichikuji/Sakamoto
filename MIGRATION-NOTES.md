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

## Remaining gates

- The base is accepted. `/info` is the next small candidate; inspect its pinned Python tests and compare behavior before accepting or changing the inherited Go code.
- This slice did not run Python tests (no Python changed) or native voice/tagged tests. The retained voice Docker target was not rebuilt or exercised; its existence is not validation.
- No voice claim: the inherited short tone/WAV path does not satisfy sustained playback, interruption recovery or cleanup acceptance. Do not expand music until the separate voice gate passes.
- No Python module audit or bug inventory in this slice. Inspect each feature and its tests immediately before porting it.
