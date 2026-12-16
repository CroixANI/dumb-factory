# Tasks

## 1. Multi-Harness Coder & PR Attribution

- [ ] 1.1 Refactor provider normalization and Codex temp-schema helpers in `internal/runner/` and add `Provider` adapters (`claude`, `antigravity`/`agy`, `codex`) to `SubprocessCoder` in `internal/runner/coder.go`; verify command construction, fake-binary execution (envelope + codex `-o`), and unknown-provider error handling in `internal/runner/coder_test.go` plus all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`).

- [ ] 1.2 Add `CoderProvider string` to `runner.PublishOptions` in `internal/runner/publish.go` so `PublishPR` best-effort applies `agent:<provider>` via `AddPRLabel` (warning without failing PR creation on label error); verify with unit tests in `internal/runner/publish_test.go` plus all `AGENTS.md` checks.

## 2. Wiring, Skills & Hardening

- [ ] 2.1 Wire `Provider: cfg.Coder.EffectiveProvider()` and `CoderProvider` in `main.go`, `review_loop.go`, and `lifecycle.go`, fix `--once` idle log ordering (emit exiting message only after `onIdle` completes), and verify with unit tests in `main_test.go` / `lifecycle_test.go` plus cross-platform builds and all `AGENTS.md` checks.

- [ ] 2.2 Update `.agents/skills/implement-issue/SKILL.md`, `.agents/skills/archive-milestone/SKILL.md`, `docs/architecture.md`, and `docs/tool-setup.md` for `Co-Authored-By` trailers, `agent:<provider>` PR labels, and symmetric multi-harness coder support (`coder = agy, reviewer = claude`), and verify all `AGENTS.md` checks pass.
