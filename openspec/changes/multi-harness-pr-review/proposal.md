# Proposal

## Why

`dumb-factory` currently hands every pull request created by the coder straight to a human for review without an automated second-opinion check from a different LLM harness. Adding structured `coder` and `reviewer` configuration in `config.json` alongside a multi-harness read-only reviewer loop (`claude`, `antigravity`/`agy`, `codex`) catches bugs, spec mismatches, and edge cases automatically before a human ever reviews the PR.

## What Changes

- Evolve `config.json` to support nested structured `coder` and optional `reviewer` JSON objects (`provider`, `binary`, `model`, `effort`, `skill`, and `max_rounds` for reviewer) using Go stdlib `encoding/json` only, while staying 100% backwards-compatible with legacy string `"coder": "claude"` configs via custom `UnmarshalJSON`.
- Forward optional `model` and `effort` settings to headless coder and reviewer CLI invocations.
- Introduce a `runner.Reviewer` interface and multi-harness `SubprocessReviewer` with read-only headless adapters for `claude`, `antigravity` (`agy`), and `codex` (each enforcing structured JSON output and saving full per-round transcript logs to `log_dir`).
- Add a repository review skill (`.agents/skills/review-pr/SKILL.md`, compliant with the Agent Skills Specification) instructing the read-only reviewer how to audit `git diff origin/main...HEAD` against `AGENTS.md` and OpenSpec specs and emit structured `{ verdict, summary, comments }` JSON.
- Add host-side PR review helpers (`Draft` PR creation, pushing fix commits on subsequent rounds, posting per-round review comments, marking PR ready on approval, and applying a `needs-human-review` label when review rounds are exhausted).
- Wire an automated Draft PR review loop into issue workers: when `reviewer` is configured, publish the PR as Draft, iterate review -> comment -> coder fix -> push up to `max_rounds` (default `3`), mark Ready for Review (`gh pr ready`) on `approve` before `WaitForMerge`, or leave the PR as Draft with `needs-human-review` if `max_rounds` is exhausted or the reviewer errors.

## Capabilities

### New Capabilities
- `agent-harness-config`: Structured nested JSON configuration for `coder` and optional `reviewer` agents (`provider`, `binary`, `model`, `effort`, `skill`, `max_rounds`) with backwards compatibility for legacy string `"coder"` values and provider-to-binary defaults (`claude`, `antigravity`/`agy`, `codex`).
- `automated-pr-review`: Multi-harness read-only PR code review adapters (`claude`, `agy`, `codex`), Draft PR review/fix iteration loop with per-round GitHub comments, approval promotion (`gh pr ready`), human-review escalation (`needs-human-review`), and the offline `review-pr` workflow skill.

### Modified Capabilities
<!-- No existing spec requirements change when reviewer is omitted. -->

## Impact

- `internal/config`: introduces `AgentConfig` and `ReviewerConfig` structs with custom `UnmarshalJSON`, provider normalization, default binaries, `DefaultReviewSkill`, and `DefaultMaxReviewRounds`; updates `main.go`/`lifecycle.go` call sites to `cfg.Coder.EffectiveBinary()`.
- `internal/runner`: adds `reviewer.go` + `reviewer_test.go` (`Reviewer`, `SubprocessReviewer`, `ReviewResult`, `ReviewComment`, `ParseReviewOutput`, harness adapters for `claude`/`agy`/`codex`), adds `Model`/`Effort` on `SubprocessCoder`, and extends `publish.go` with `Draft`, `PushBranch`, `CommentPR`, `ReadyPR`, `AddPRLabel`, and `FormatReviewComment`.
- `.agents/skills/review-pr/SKILL.md`: new Agent Skills Specification compliant review skill.
- `main.go` & `review_loop.go`: wires Draft PR creation and the bounded reviewer/coder fix loop in `issueWorker.run`.
- `docs/architecture.md`, `docs/tool-setup.md`, `docs/repo-setup.md`, `README.md`: document nested `coder`/`reviewer` config, multi-harness adapters, and the Draft PR review lifecycle.
