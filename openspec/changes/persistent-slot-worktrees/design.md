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

### 1. Persistent slot layout & lockfile
- Persistent slots live at `<UserCacheDir>/dumb-factory/<owner>-<repo>/slots/slot-<S>/` (outside `<timestamp>-pid-<PID>` so they survive restarts).
- Lockfile `<UserCacheDir>/dumb-factory/<owner>-<repo>/slots/slot-<S>.lock` created with `os.O_CREATE|os.O_EXCL|os.O_WRONLY` containing PID + timestamp (cross-platform stdlib without platform-specific `flock` syscalls!).
  - On startup/acquire: if the lock file exists, check whether the recorded PID is still alive (best-effort) or skip to the next free slot index (`slot-1`, `slot-2`, ..., `slot-K`); release the lock file in `CleanupSlot` / `Close`.

### 2. Deterministic worktree hygiene before each task
- `PrepareSlot(ctx, slot int)`:
  1. Refresh `origin/main` via `resolveBaseRefLocked`.
  2. If `<slotPath>` does not exist (or `.git` pointer is broken), create it via `git worktree add --detach <slotPath> <baseRef>`.
  3. If `<slotPath>` already exists:
     - Best-effort abort leftover states (`git rebase --abort`, `git merge --abort`, `git cherry-pick --abort`).
     - `git -C <slotPath> checkout --detach --force <baseRef>`
     - `git -C <slotPath> reset --hard <baseRef>`
     - `git -C <slotPath> clean -fdx` with `-e <path>` for every sanitized entry in `worktree_keep_paths` (rejecting paths containing `..` or absolute paths).

### 3. Named worktrees (`archive-milestone-<M>`) stay ephemeral
- One-off orchestrator workflows (`PrepareNamed` / `CleanupNamed`) continue using the per-process ephemeral `<runtimeDir>/worktrees/<name>` directory so archiving never disturbs persistent coding slots.

## Risks / Trade-offs

- **Dirty untracked files inside a kept path (`worktree_keep_paths`)** → Explicitly opt-in (`worktree_keep_paths` defaults to empty `[]`, so default behavior runs full `git clean -fdx`).
- **Stale lockfile after `SIGKILL`** → PID liveness check / clear log message and `dumb-factory` picking next free slot index prevents deadlocks.
