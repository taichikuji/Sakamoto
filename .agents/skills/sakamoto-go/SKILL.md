---
name: sakamoto-go
description: Plan, port, review, test, or publish the Go rewrite of Sakamoto on the isolated go branch. Preserve the Python bot's user-facing behavior and verify Discord voice on Linux ARM64 without changing production.
---

# Sakamoto Go migration

## 1. Read before porting

- Read `AGENTS.md`, `CONTEXT.md`, the Go code and `go/README.md`, and the corresponding Python code and tests. Verify the checkout and pin the Python `main` SHA used as the behavioral baseline. If `go-dot` is absent, recover or start it locally only when the task calls for implementation; never assume the old remote branch still exists.
- Define one observable contract: command inputs, replies and visibility, permissions, state changes, errors, and cleanup. Capture representative cases from the pinned Python implementation; run equivalent cases in Go. Test behavior, not identical formatting or internals, unless exact output matters. Document deliberate differences and do not preserve a known bug just for parity.
- Keep Python `main`, production credentials, and deployment untouched. Register commands only in the selected test guild. Keep `bash go/init-docker.sh` working with the development `.env`; verify the checkout if paths have changed rather than inventing replacements.

## 2. Ship one working slice

- Use DisGo and idiomatic Go. Reuse the current Go path, then the standard library or an existing dependency. Do not copy Python class hierarchies or create interfaces, worker pools, packages, or config for future slices. Preserve permission checks, input validation, and error handling.
- For voice, make session ownership explicit. Give every background operation a cancellation and exit path; clean up timers, connections, streams, and child processes on failure, skip, disconnect, and shutdown. An old callback must not alter a replacement session. Test overlapping `/play` requests, `/skip` during loading, or stale callbacks when the slice touches those paths.

## 3. Prove voice before expanding music

- Use a separate development token, test guild, and a Linux ARM64 container. Verify that voice uses a real DAVE provider; a successful join alone is not proof of working audio.
- Start with a local Opus track long enough to catch the previous early cutoff. Verify audible playback, interrupt and recover the voice connection, then leave cleanly. Exercise the same FFmpeg path as Python next. Keep YouTube and Radio Garden out of the first test so an extractor or upstream failure cannot mask a Discord voice problem.
- If comparing Python and Go, use the same host, stream or file, codec settings, FFmpeg build, and container limits. Record RAM and CPU in idle and steady playback; distinguish the bot process from FFmpeg and report the total too. Do not call a mock, a cross-build, or a short beep proof of live playback.

## 4. Verify before publishing

- Add a focused test through the changed entry point. Prefer plain Go tests and small table-driven cases where several inputs share a contract. Run `gofmt` on changed Go files, `go test ./...`, and `go vet ./...`. Run `go test -race ./...` on a supported environment for shared-state changes. For voice changes, also run the tagged tests documented in `go/README.md`. Use the real target for live playback; report any check not run and do not widen the voice port if that gate is blocked.
- Match recent `main` commit titles: `type(scope): short imperative in English` (omit scope when it adds nothing), e.g. `feat(info): port /info to Go`. Lowercase except proper names; add a body only for a useful constraint or trade-off. When asked to publish, push only the intended branch and verify the remote head.

## References, only as needed

- [mizchi: translate-programming-language](https://github.com/mizchi/skills/tree/main/translate-programming-language) for cases generated from the source runtime, semantic parity, and staged migration. Use the parity approach; do not shadow or duplicate Discord events in production.
- [samber: golang-concurrency](https://github.com/samber/cc-skills-golang/tree/main/skills/golang-concurrency) when changing session state, cancellation, channels, or goroutine lifetimes.
- [samber: golang-testing](https://github.com/samber/cc-skills-golang/tree/main/skills/golang-testing) and the [Go race detector guide](https://go.dev/doc/articles/race_detector) for deterministic test cases and concurrency verification. These are references, not requirements to add test dependencies.
- [DisGo voice documentation](https://disgo.dev/docs/disgo/voice/) for the actual playback and DAVE setup.
- [Ponytail](https://github.com/DietrichGebert/ponytail/tree/main/skills/ponytail) for the smallest slice that actually works. Skip speculative abstractions, not checks. None of the linked skills are required installs.
