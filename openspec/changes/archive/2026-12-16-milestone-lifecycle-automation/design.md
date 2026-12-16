# Design

## Context

`dumb-factory` v0.0.2 executes up to `slots` concurrent issue workers in `main.go` using `internal/git.WorktreeManager`, `internal/github` claim/issue selection, and `internal/runner` offline coder execution + host-side PR publishing (`PublishPR`, `WaitForMerge`). See `proposal.md` for motivation and `specs/` for behavioral contracts.

Key constraints:
- Go standard library only (zero external dependencies in `go.mod`).
- Cross-platform builds (`linux/amd64`, `darwin/arm64`, `windows/amd64`).
- Offline sandboxed coder (`claude -p`): no `github.com` network access or `gh` credentials inside the coder; all `git fetch`/`git push`/`gh` calls execute on the host.

## Goals / Non-Goals

**Goals:**
- Automate closing completed `type:feature` issues (`auto_close_features`) with strict protection against closing empty draft features.
- Automate archiving active OpenSpec changes into a dedicated PR (`auto_archive_openspec` + `archive_skill`) and waiting for merge before closing a completed `release/*` Milestone (`auto_close_milestone`).
- Keep all lifecycle actions strictly opt-in (`false` by default) and run them only when the worker pool is idle (`len(active) == 0`).
- Partition tasks cleanly into disjoint files so early tasks can execute concurrently with `dumb-factory --slots 2`.

**Non-Goals:**
- Multi-milestone task filtering (`--milestone` flag for restricting issue pickup) — deferred to a future change.
- Updating GitHub Projects v2 board columns or live `progress/` telemetry — deferred to Idea 3.
- Auto-merging the archive PR (human review and merge remain mandatory per `AGENTS.md`).

## Decisions

### 1. Idle-only lifecycle reconciliation in `pool.run`
- **Decision:** Add an optional `onIdle func(ctx context.Context) bool` callback to `pool` in `main.go`, invoked only when `len(active) == 0 && !stopping` and `dispatch` found zero workable issues (`dispatched == 0 && ok`). If `onIdle` performs state-changing work (e.g. closing a Feature or closing a Milestone), `pool.run` re-evaluates immediately on the next iteration before sleeping; under `--once`, `onIdle` runs once when no tasks were dispatched or right after the dispatched batch drains.
- **Rationale:** Guarantees feature closure and Milestone archiving never race against active issue workers or partially merged batches, and keeps scheduling single-threaded inside the coordinator goroutine.

### 2. Multi-source Feature child-task resolution in `internal/github/lifecycle.go`
- **Decision:** Put all new GitHub lifecycle functions in a dedicated file `internal/github/lifecycle.go` (plus `internal/github/lifecycle_test.go`) to keep `issues.go` focused and avoid merge conflicts with other packages:
  - `ListMilestoneIssues(owner, repo string, milestoneNumber int)` via `gh issue list --repo ... --state all --milestone <title> --limit 200 --json number,title,body,state,labels,milestone` (or fetching all issues for the repo/milestone).
  - `ExtractFeatureChildTasks(feature Issue, allIssues []Issue, subIssues []int) []int` combining:
    1. Markdown checklist items in `feature.Body`: `(?m)^\s*-\s*\[[ xX]\]\s*#(\d+)\b`
    2. `Part of #<F>` references in other issues' bodies: `(?i)\bpart\s+of\s+#(\d+)\b`
    3. Optional GraphQL `subIssues(first: 50) { nodes { number state } }` (best-effort; falls back gracefully if GraphQL errors).
  - Never include the feature's own issue number as its child, require `len(children) >= 1`, and verify every child is `CLOSED` before calling `CloseIssueWithComment(owner, repo, feature.Number, comment)`.
- **Rationale:** Mirrors the existing resilient multi-source pattern used for `Blocked by` (body text + GraphQL) and prevents empty draft Features from ever being closed prematurely.

### 3. OpenSpec change discovery & existence check on `origin/main`
- **Decision:** `ExtractOpenSpecChanges(texts ...string) []string` scans the Milestone description and all Feature issue bodies in that Milestone using `(?i)openspec/changes/([a-z0-9][a-z0-9-]*)`, ignoring `"archive"` and returning sorted unique change names.
- Before launching the archive coder, the host refreshes `origin/main` (`runner.SyncOriginMain` or `WorktreeManager.PrepareNamed`) and checks which extracted change names still exist at `openspec/changes/<name>` inside the prepared worktree (or via `git ls-tree -d origin/main openspec/changes/<name>`). Checking via `git ls-tree` before creating a worktree avoids creating/cleaning up a worktree when everything is already archived!
- **Rationale:** Reliable even when a user already archived a change manually — `dumb-factory` sees zero active change directories on `origin/main` and proceeds directly to closing the Milestone.

### 4. Dedicated archive PR branch convention & reuse across restarts
- **Decision:** Archive PRs for Milestone number `M` always use deterministic branch name `spec/archive-milestone-<M>` and worktree name `archive-milestone-<M>` (via `WorktreeManager.PrepareNamed` / `CleanupNamed`).
- Before starting the coder, `github.FindOpenArchivePR(owner, repo, milestoneNumber)` checks open PRs for `headRefName == "spec/archive-milestone-<M>"`. If found, `dumb-factory` logs reuse and calls `runner.WaitForMerge` on that PR directly.
- When publishing a new archive PR, `main` reuses existing `runner.PublishPR` with `IssueNumber: 0` (so no `Closes #0` is appended) and `Milestone: ms.Title`.
- If the coder fails, `PublishPR` fails, or `WaitForMerge` returns `runner.PRClosed`, the Milestone is **not** closed and is placed in `milestoneCooldowns[ms.Number] = now.Add(poll)`.
- **Rationale:** Deterministic branch naming makes duplicate detection trivial across restarts with zero extra GitHub labels or local state files.

### 5. Named worktrees in `internal/git`
- **Decision:** Refactor `WorktreeManager.Prepare(ctx, issueNumber)` and `Cleanup(issueNumber)` to delegate to `PrepareNamed(ctx, "issue-"+strconv.Itoa(issueNumber))` and `CleanupNamed("issue-"+strconv.Itoa(issueNumber))`, sanitizing names through `sanitizeSegment` and rejecting empty names.
- **Rationale:** Zero code duplication, preserves exact mutex serialization and cleanup semantics, and works identically across Linux, macOS, and Windows.

## Risks / Trade-offs

- **Offline coder cannot run `npx openspec validate` inside sandbox** → `.agents/skills/archive-milestone/SKILL.md` gives the coder the exact canonical spec-sync rules (no delta headers remaining, `# <capability> Specification` title, verbatim `## Purpose`, `## Requirements`, move directory to `openspec/changes/archive/YYYY-MM-DD-<name>/`), plus full `AGENTS.md` Go checks; human reviews the archive PR before merging.
- **Closed-milestone reopen race** → `release.yml` already checks `git ls-remote` for existing `release/X.Y.Z` tags, so closing a Milestone is idempotent on GitHub Actions.
- **Parallel tasks touching `openspec/changes/milestone-lifecycle-automation/tasks.md`** → Tasks 1.1, 1.2, 2.1, 2.2 sit in separate files and sections; keeping each task scoped cleanly minimizes merge conflicts when running with `--slots 2`.
