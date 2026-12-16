# Design

## Context

`release/0.0.4` introduced `config.AgentConfig` (`EffectiveProvider()`, `EffectiveBinary()`, `Model`, `Effort`) and `runner.SubprocessReviewer` with verified adapters for `claude`, `agy` (`antigravity`), and `codex`. `SubprocessCoder` still constructs Claude-only CLI flags. See `proposal.md` and `specs/`.

## Goals / Non-Goals

**Goals:**
- Reuse one clean provider-dispatch pattern across `SubprocessCoder` and `SubprocessReviewer` (stdlib only, zero external deps).
- Enable swapped combinations such as `coder: antigravity` + `reviewer: claude` or `coder: codex` + `reviewer: antigravity`.
- Make agent-created PRs instantly recognizable in GitHub PR lists (`agent:<provider>` label) and commit history (`Co-Authored-By`).

**Non-Goals:**
- Changing `config.json` schema (already supports nested `coder` and `reviewer` since `0.0.4`).
- Creating a separate GitHub App / bot account for PR authorship.

## Decisions

### 1. Provider-aware `SubprocessCoder` mirroring `SubprocessReviewer`
- Add `Provider string` on `runner.SubprocessCoder` (defaulting to `"claude"` when empty so all existing callers remain backwards-compatible).
- Share `normalizeProvider`, `writeTempSchema`, and heartbeat/log helpers between `coder.go` and `reviewer.go` inside `package runner`.
- Verified headless write-capable flags:
  - `claude`: `-p --output-format json --json-schema <schema> --permission-mode acceptEdits --allowedTools <tools> --max-turns 200` (+ `--model`, `--effort`).
  - `antigravity` / `agy`: `-p --output-format json --json-schema <schema> --mode accept-edits --sandbox` (+ `--model`, `--effort`).
  - `codex`: `codex exec -s workspace-write --ephemeral --output-schema <schemaFile> -o <outFile> -C <workDir>` (+ `--model`) + `-`.

### 2. Best-effort `agent:<provider>` label in `PublishPR`
- Add `CoderProvider string` to `runner.PublishOptions`. After `gh pr create` returns `prURL`, if `CoderProvider != ""`, call `AddPRLabel(opts.Repo, prURL, "agent:"+provider)` — logging a warning on error rather than failing the already-created PR.

### 3. Hardening from repo-wide code review
- Fix the cosmetic `--once` log ordering in `main.go` (don't log `"no workable open issues (--once); exiting"` before running `onIdle` lifecycle automation).
- Fold any additional concrete findings from the pre-`0.0.5` repository-wide review into Task 3.1 before creating GitHub issues.

## Risks / Trade-offs

- **Harness sandbox differences (`agy --sandbox`, `codex -s workspace-write`)** → Both stay strictly sandboxed; host continues to perform `git fetch`, `git push`, and `gh pr create` cleanly regardless of harness network restrictions.
