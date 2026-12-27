# Design

## Context

The [scheduler](../../../internal/factory/factory.go) reserves a slot before invoking `Pool.Work`. [The composition root](../../../main.go) forwards that slot to `Delivery.RunIssue`, which passes it to the [issue worker](../../../internal/delivery/issue_worker.go). The worker uses it for logging and telemetry, but worktree preparation and cleanup are keyed by issue number. The shared [worktree manager](../../../internal/git/worktree.go) creates the detached checkout at `<runtimeDir>/worktrees/issue-<N>` and the worker attempts cleanup before returning, including on failure or cancellation. The runtime root is `<UserCacheDir>/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/`, with a temp directory fallback when the user cache directory cannot be resolved.

Cold checkout creation discards build and dependency caches between issues. The [proposal](proposal.md) and [runtime workspace delta](specs/runtime-workspace/spec.md) describe the reuse intended for ordinary issue delivery.

## Goals / Non-Goals

**Goals:**
- Reuse per-slot worktrees cleanly across issues and restarts by default (`worktree_mode: "persistent"`).
- Reset tracked state and remove untracked state between issues, with explicit exceptions for configured caches (`worktree_keep_paths`).
- Protect persistent slot directories from concurrent `dumb-factory` processes targeting the same repository.
- Keep `"ephemeral"` mode available for strict clean-room isolation.

**Non-Goals:**
- Shallow clones or sparse-checkout configuration (can be layered on later if monorepos require it).

## Decisions

### 1. Persistent slot ownership
- Persistent slots live at `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/slot-<S>/`, outside the per-process runtime root, using separate normalized owner and repository components.
- Reuse the repository ownership required by [runtime-workspace](../../specs/runtime-workspace/spec.md#requirement-one-active-factory-per-local-repository-identity) in both modes. At startup `main.go` acquires `store.RepoLock` at `<stateRoot>/dumb-factory/<owner>/<repo>/factory.lock` for the case-insensitive GitHub identity, before allocating the runtime directory. The lock prevents a second factory for that repository even from a different clone. The worktree manager still verifies that any reused slot belongs to the current clone.
- The scheduler owns the slot until the worker returns; delivery selects and releases the worktree within that reservation. The worktree manager guards against duplicate slot preparation and uses its existing mutex for host-managed Git operations. Keep telemetry and transcripts outside the checkout.

### 2. Deterministic worktree hygiene before each task
- For persistent ordinary issue worktrees, `internal/delivery` passes the scheduler-assigned slot and the validated `WorktreeKeepPaths` from its existing configuration to `PrepareSlot(ctx context.Context, slot int, keepPaths []string)` on each call.
  1. Use `resolveBaseCommitLocked` under the worktree manager mutex. It fetches and verifies `origin/main`, with a local `HEAD` fallback only after a failed fetch with no local `origin/main`. Use the resolved SHA for the remaining steps.
  2. Create a new slot with `git worktree add --detach <slotPath> <baseSHA>` when the path is available.
  3. Before resetting or recreating a slot, verify that any existing checkout or registration at that path belongs to this manager's persistent slots in the current clone. Refuse foreign or unproven ownership and honor the manager's protection for active or retained branch worktrees.
     Check for retained edits and unfinished work before any destructive operation. Refuse a checkout whose owner cannot be established, even after restart.
  4. For a verified slot being reused:
     - Best-effort abort leftover states (`git rebase --abort`, `git merge --abort`, `git cherry-pick --abort`).
     - `git -C <slotPath> checkout --detach --force <baseSHA>`
     - `git -C <slotPath> reset --hard <baseSHA>`
     - `git -C <slotPath> clean -fdx` with `-e <path>` for each entry in `keepPaths`. Configuration validation rejects paths containing `..` and absolute paths.

### 3. Worktree lifecycle by delivery path

| Workflow | Checkout and lifecycle |
|---|---|
| Ordinary issue | `Delivery.RunIssue` holds the assigned checkout through implementation, review and fixes, in-worker conflict repair and merge monitoring. On completion, failure or cancellation, it releases the persistent worktree for later cleaning or cleans up the ephemeral `issue-<N>` checkout. |
| Standalone conflict repair | Reconciliation for a published PR without its original worker checkout uses `PrepareBranch` and `CleanupNamed` at `<runtimeDir>/worktrees/repair-pr-<PR>`. |
| PR review resume | `ResumeStep` calls `PrepareVerifiedBranch` at the authorized published head in `<runtimeDir>/worktrees/resume-pr-<PR>`. Its [`BranchWorktree`](../../../internal/git/branch_worktree.go) lease owns release, preserving commits or retaining the checkout when necessary. |
| Milestone archival | The archive coder uses `PrepareNamed` and `CleanupNamed` at `<runtimeDir>/worktrees/archive-milestone-<M>`. Later archive PR conflict repair uses the standalone repair path. |

Persistent slot directories sit outside `WorktreeManager.Close`'s per-process runtime cleanup. That cleanup still observes verified branch checkout protections.

## Risks / Trade-offs

- **Dirty untracked files inside a kept path (`worktree_keep_paths`)** → Explicitly opt-in (`worktree_keep_paths` defaults to empty `[]`, so default behavior runs full `git clean -fdx`).
- **Abrupt termination** → The repository lock releases when the process exits. Prepare the reused worktree from a clean base before starting its next task.
