# Tasks

## 1. Structured Agent Config & Multi-Harness Reviewer Runner

- [x] 1.1 Introduce nested `AgentConfig` (`Provider`, `Binary`, `Model`, `Effort`, `Skill`) and `ReviewerConfig` (`AgentConfig`, `MaxRounds`) in `internal/config/config.go` with custom `UnmarshalJSON` keeping backwards compatibility with legacy string `"coder": "claude"`, provider normalization (`claude`, `antigravity`/`agy`, `codex`) and default binary mapping, `DefaultReviewSkill = ".agents/skills/review-pr/SKILL.md"`, `DefaultMaxReviewRounds = 3`, `Enabled()`, `EffectiveSkill()`, and `EffectiveMaxRounds()`; update existing `cfg.Coder` call sites in `main.go` and `lifecycle.go` to `cfg.Coder.EffectiveBinary()` so the repo compiles cleanly; update `docs/tool-setup.md` with nested `coder`/`reviewer` JSON examples and field reference; verify with unit tests in `internal/config/config_test.go` plus all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`).

- [x] 1.2 Add optional `Model` and `Effort` fields to `runner.SubprocessCoder` in `internal/runner/coder.go` (forwarding `--model` and `--effort` when non-empty), and create `internal/runner/reviewer.go` + `internal/runner/reviewer_test.go` implementing the `Reviewer` interface, `ReviewResult` / `ReviewComment`, `ParseReviewOutput` (envelope + direct JSON), and `SubprocessReviewer` with read-only headless adapters for `claude`, `antigravity` (`agy`), and `codex` (using temp schema/output files cleaned via `defer`) plus per-round transcript logging in `LogDir`; verify with unit tests in `internal/runner/coder_test.go` and `internal/runner/reviewer_test.go` plus all `AGENTS.md` checks.

## 2. Host PR Review Helpers & Review Skill

- [x] 2.1 Extend `internal/runner/publish.go` and `internal/runner/publish_test.go` with `PublishOptions.Draft` (`--draft`), `PushBranch(workDir, branch, logger)` (verifying clean working tree and pushing new commits to `origin`), `CommentPR(repo, prURL, body)`, `ReadyPR(repo, prURL)` (`gh pr ready`), `AddPRLabel(repo, prURL, label)` (best-effort label creation + `gh pr edit --add-label`), and pure `FormatReviewComment(round, maxRounds, provider, model, res)` markdown formatter; verify with unit tests plus all `AGENTS.md` checks.

- [x] 2.2 Create `.agents/skills/review-pr/SKILL.md` (compliant with Agent Skills Specification YAML frontmatter) defining the read-only code review rubric against `git diff origin/main...HEAD`, `AGENTS.md`, and referenced OpenSpec specs (reserving `request_changes` for genuine bugs/spec violations/missing tests and approving minor nits) and the exact `{ verdict, summary, comments }` JSON output contract; document `review-pr/SKILL.md` in `docs/repo-setup.md`; verify YAML frontmatter validity plus all `AGENTS.md` checks.

## 3. Draft PR Review Loop Integration & Architecture Docs

- [ ] 3.1 Wire `cfg.Coder` (`Model`/`Effort`) and optional `cfg.Reviewer` into `main.go` and a new `review_loop.go` (depends on 1.1, 1.2, 2.1): when reviewer is disabled, preserve direct non-draft PR behavior; when reviewer is enabled, publish PR as Draft, run up to `MaxRounds` review/fix iterations in the same worktree (posting per-round comments via `CommentPR`, re-running coder with review findings on the same branch and pushing fixes via `PushBranch` on `request_changes`), promote via `ReadyPR` on `approve` before `WaitForMerge`, or leave PR as Draft with `needs-human-review` label when `MaxRounds` is exhausted or reviewer errors; verify with unit tests in `review_loop_test.go` covering all branches plus all `AGENTS.md` checks and cross-platform builds.

- [ ] 3.2 Update `docs/architecture.md` and `README.md` (depends on 3.1) to document the multi-harness `Reviewer` adapters (`claude`, `agy`, `codex`), nested `coder`/`reviewer` config, Draft PR review/fix loop and `needs-human-review` escalation, updated Mermaid system/sequence diagrams, and remove the completed v2 reviewer placeholder; verify all `AGENTS.md` checks pass.

## Workflow follow-up

- After all tasks are merged, run `dumb-factory` with lifecycle automation enabled to auto-close the Feature, archive `multi-harness-pr-review` via PR, and close Milestone `release/0.0.4`, then perform a full repository-wide Code Review.
