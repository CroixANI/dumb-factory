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
  - `antigravity` / `agy`: `-p=<prompt> --output-format json --json-schema <schema> --mode accept-edits --sandbox` (+ `--model`, `--effort`).
  - `codex`: `codex exec -s workspace-write --ephemeral --output-schema <schemaFile> -o <outFile> -C <workDir>` (+ `--model`) + `-`.

### 2. Best-effort `agent:<provider>` label in `PublishPR`
- Add `CoderProvider string` to `runner.PublishOptions`. After `gh pr create` returns `prURL`, if `CoderProvider != ""`, call `AddPRLabel(opts.Repo, prURL, "agent:"+provider)` — logging a warning on error rather than failing the already-created PR.

Preserve existing label metadata. Attempt creation only for absent labels, tolerate concurrent creation and never use forced updates. Use distinct provider colors and reserve red for escalation.

### 3. Treat agent responses as untrusted input

Check error envelopes before decoding any success payload. Validate required field presence, types and allowed values for direct JSON, structured output and nested result JSON. Distinguish missing fields from nullable fields. Use a strict Codex schema with all keys required, nullable optional values and no extra properties. Preserve legacy Claude defaults and custom executable overrides.

Resolve the checked-out local branch and HEAD from the worktree for issue, archive and fix runs. Reject detached, protected, dirty or mismatched state. Validate branch syntax, reject option and refspec input, verify origin against the configured repository and construct explicit push targets from validated refs. Carry the resolved branch into fixes even when the coder omitted it. Treat supplied PR URLs as hints requiring host verification before any PR action.

### 4. Review the published commit

Compare local HEAD to the open Draft head before each round. Record that SHA in the comment. Recheck the clean worktree, branch and SHA after review and query GitHub again immediately before Ready. On divergence or failed verification, stop promotion and request human review on the verified PR. Verify each pushed fix before starting another round. Keep public escalation reasons fixed as implemented in #55 (C3).

### 5. Bound host work and aggregate outcomes

Thread context through GitHub reads, polling, writes, publication and git operations. Share a stdlib command helper with per-command deadlines and bounded pipe waits. Give cleanup its own bounded context. Check cancellation after blocking calls and before dispatch or mutation. Drain worker results before cleanup. Keep normal polling and cooldown behavior in continuous mode.

Track dispatch, worker and idle errors independently from whether idle reconciliation changed state. Preserve technical failures through escalation. Aggregate failures after draining the batch. Emit one final exit message and only announce backoff when a retry is scheduled.

### 6. Reconcile complete GitHub state

Follow REST pages and GraphQL cursors to exhaustion. Sort after collecting all pages. Retain repository identity for native references and use authoritative blocker state. Combine native and text relationships. Fall back to text only for explicitly unsupported relationships. On transient or partial results defer affected decisions and report a warning.

Refresh milestone counts, state and release title immediately before closure. When archiving is enabled, refresh origin/main and verify both originally referenced and newly discovered changes after merge. Leave the milestone open on uncertainty.

## Risks / Trade-offs

- Separate GitHub reads and writes leave a small race window. Keep verification adjacent to mutation.
- Full pagination increases API usage. Defer on rate limits and avoid tight retries.
- Harness permissions differ. Keep network publication on the host.

## Scope boundaries

PR #55 already covers C3. Defer interrupted Draft recovery (M9) to 0.0.6 and partial publication recovery (M7) to 0.0.7. CI path filters and inter-process locking are separate work.

## Conflict recovery during publication and merge waiting

The host fetches main and checks the exact candidate against the refreshed base using a non-mutating three-way merge check (for example, git merge-tree --write-tree). Distinguish conflicts from command failures. Before publishing, handing off for review or marking Ready, require a clean result for the current pair of commits. An outdated branch alone is insufficient evidence of a conflict.

Poll PR state, head, base and mergeability together. Handle merged and closed first. Retry unknown or unavailable results with bounded backoff. On confirmed conflict, verify ownership and unchanged head, return a Ready PR to Draft and have the coder integrate the fetched base locally on the existing branch. Preserve independent edits such as adjacent task completions. Run all repository checks, verify the resolved tree and push normally from the host. Never force push, merge the PR or edit a human-owned branch. Invalidate previous approval and repeat configured review on the new SHA.

Use the same path for issue and archive PRs. During idle reconciliation, detect tracked factory PRs returned to Ready after a released slot. Deduplicate by PR and head across active watchers. Keep explicit human handoffs paused. Bound repair attempts separately from review rounds and escalate on exhaustion, unsafe state or ambiguous resolution. Honor cancellation throughout.
