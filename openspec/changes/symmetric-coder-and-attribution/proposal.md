# Proposal

## Why

In `release/0.0.4`, `SubprocessReviewer` gained multi-harness support (`claude`, `antigravity`/`agy`, `codex`), while `SubprocessCoder` still hardcodes Claude Code CLI flags. In addition, PRs opened by `dumb-factory` currently show only the human PAT owner in GitHub's PR list, making it hard to distinguish agent-authored PRs at a glance. Making the coder role symmetric across harnesses and adding PR attribution (`agent:<provider>` label + `Co-Authored-By` trailer) enables configurations like `coder = agy, reviewer = claude` and clear auditability in GitHub history.

## What Changes

- Extend `runner.SubprocessCoder` with a `Provider` field and headless execution adapters for `claude`, `antigravity` (`agy`), and `codex` (sharing provider normalization and temp-schema helpers with `SubprocessReviewer`), while keeping Go stdlib-only zero external dependencies.
- Forward `cfg.Coder.EffectiveProvider()` in `main.go` and `lifecycle.go` (for both issue implementation and Milestone archive runs).
- Add automatic PR attribution in host-side `runner.PublishPR`: apply an `agent:<provider>` label (e.g. `agent:claude`, `agent:antigravity`, `agent:codex`, created best-effort if missing) to every PR published by `dumb-factory`.
- Update `.agents/skills/implement-issue/SKILL.md` and `.agents/skills/archive-milestone/SKILL.md` to include a `Co-Authored-By` git commit trailer matching the active coding agent so commit history displays dual avatars on GitHub.
- Validate agent output, publication targets and the exact commit reviewed before promoting a Draft.
- Check for merge conflicts before publishing, before review and Ready, and while waiting for merge. Route confirmed conflicts back to the coder.
- Bound host commands, paginate GitHub data and recheck release eligibility immediately before closure.
- **BREAKING** for scripts relying on unconditional success. `--once` returns 1 for failed batches and logs exit after idle work.

## Capabilities

### New Capabilities
- `multi-harness-coder`: Headless coding execution adapters in `SubprocessCoder` supporting `claude`, `antigravity` (`agy`), and `codex` with structured JSON output and per-run transcript logging.
- `pr-attribution`: Host-applied `agent:<provider>` PR labels and commit `Co-Authored-By` trailers so agent-authored PRs and commits are immediately identifiable in GitHub lists and git history.

### Modified Capabilities
- `automated-pr-review` — validate verdicts and bind decisions to the published commit.
- `issue-claim-tracking` — validate publication and discover claims and blockers across pages.
- `worker-pool` — bound cancellation and report batch outcomes.
- `feature-auto-close` — require complete child discovery.
- `milestone-auto-release` — recheck release state and archive results.

## Impact

- `internal/runner/coder.go` & `internal/runner/coder_test.go`: provider-aware command builders (`claude`, `antigravity`/`agy`, `codex`) sharing common temp-schema / JSON envelope helpers with `reviewer.go`.
- `internal/runner/publish.go` & `internal/runner/publish_test.go`: optional `CoderProvider` on `PublishOptions` applying `agent:<provider>` label via `AddPRLabel`.
- `main.go` & `lifecycle.go`: pass `Provider: cfg.Coder.EffectiveProvider()` to `SubprocessCoder` and `CoderProvider` to `PublishPR`; clean up `--once` idle log ordering.
- `.agents/skills/implement-issue/SKILL.md`, `.agents/skills/archive-milestone/SKILL.md`, `docs/architecture.md`, `docs/tool-setup.md`.
- Host command execution, scheduler, review loop, GitHub queries and lifecycle tests. No configuration migration or new dependencies.
