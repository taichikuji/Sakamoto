---
name: sakamoto-go
description: Use when porting, reviewing, testing, or shipping changes to Sakamoto on the go-dot branch.
---

# Sakamoto Go migration

1. **Read before porting.** Check `AGENTS.md`, `CONTEXT.md`, and the matching Python code and tests on `main`. Preserve behavior users depend on; use Go and DisGo idioms rather than translating line for line. Leave Python `main` and production untouched.
2. **Ship one working slice.** Reuse the current Go path, then the standard library or an existing dependency. Avoid abstractions and dependencies for unported features. Preserve permission checks, input validation, and cleanup, including cancellation or overlapping requests when relevant.
3. **Keep the test loop simple.** Keep `bash go/init-docker.sh` working with the existing development `.env`. Register commands only in the selected test server. Don't use production credentials or deploy from this branch.
4. **Verify before publishing.** Add a focused test through the changed entry point. Run `gofmt`, `go test ./...`, and `go vet ./...`. If the slice touches voice, run the tagged tests documented in `go/README.md`. Check Linux ARM64 when the change affects the build or runtime. Report what wasn't tested live.
5. **Match the commit history.** Read recent `main` titles. Use `type(scope): short imperative in English` (omit the scope when it doesn't add context), e.g. `feat(info): port /info to Go`. Keep the summary lowercase except for proper names. Add a body only when it explains a useful constraint or trade-off. Verify the remote head after publishing.
