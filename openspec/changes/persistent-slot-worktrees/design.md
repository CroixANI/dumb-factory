# Design

## Context

`internal/git.WorktreeManager` currently creates a fresh worktree under `<runtimeDir>/worktrees/issue-<N>` for every issue and deletes it after PR merge/close. On large repositories, cold worktree creation destroys dependency/build caches on every issue. See `proposal.md` and `specs/runtime-workspace/spec.md`.

## Goals / Non-Goals

**Goals:**
- Reuse per-slot worktrees cleanly across issues and restarts by default (`worktree_mode: "persistent"`).
- Guarantee zero state leakage between tasks via strict git reset/clean while letting users preserve heavy ignored caches (`worktree_keep_paths`).
- Protect persistent slot directories from concurrent `dumb-factory` processes targeting the same repository.
- Keep `"ephemeral"` mode available for strict clean-room isolation.

**Non-Goals:**
- Shallow clones or sparse-checkout configuration (can be layered on later if monorepos require it).

## Decisions

### 1. Persistent slot ownership
- Persistent slots live at `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/slot-<S>/` (outside `<timestamp>-pid-<PID>` so they survive restarts).
- Require the repository lock introduced by `progress-and-cost-dashboard` in both modes. Within the owning process, reserve each slot once and release it after cleanup. Keep telemetry outside the cache. Distinct repositories may reuse the same slot number.

### 2. Deterministic worktree hygiene before each task
- `PrepareSlot(ctx, slot int)`:
  1. Resolve the base commit via `resolveBaseCommitLocked` and use that SHA for the remaining steps.
  2. If `<slotPath>` does not exist (or `.git` pointer is broken), create it via `git worktree add --detach <slotPath> <baseSHA>`.
  3. Before any destructive operation on an existing path, verify it is a managed worktree of the current clone. Refuse paths owned by another clone, even if its GitHub repository matches.
  4. For a verified worktree:
     - Best-effort abort leftover states (`git rebase --abort`, `git merge --abort`, `git cherry-pick --abort`).
     - `git -C <slotPath> checkout --detach --force <baseSHA>`
     - `git -C <slotPath> reset --hard <baseSHA>`
     - `git -C <slotPath> clean -fdx` with `-e <path>` for every sanitized entry in `worktree_keep_paths` (rejecting paths containing `..` or absolute paths).

### 3. Named worktrees (`archive-milestone-<M>`) stay ephemeral
- One-off orchestrator workflows (`PrepareNamed` / `CleanupNamed`) continue using the per-process ephemeral `<runtimeDir>/worktrees/<name>` directory so archiving never disturbs persistent coding slots.

## Risks / Trade-offs

- **Dirty untracked files inside a kept path (`worktree_keep_paths`)** → Explicitly opt-in (`worktree_keep_paths` defaults to empty `[]`, so default behavior runs full `git clean -fdx`).
- **Abrupt termination** → The repository lock releases when the process exits. Prepare the reused worktree from a clean base before starting its next task.
