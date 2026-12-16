# Proposal

## Why

In large repositories with heavy dependency trees or build caches (`node_modules`, Rust `target/`, .NET `bin`/`obj`, Python `.venv`), creating and deleting a brand-new `git worktree` for every single issue wastes disk I/O and forces cold rebuilds on every task. Supporting persistent per-slot worktrees that are cleanly reset between issues (while optionally preserving configured build/dependency cache paths) dramatically speeds up runs on large repositories while keeping ephemeral per-issue worktrees available as a fallback.

## What Changes

- Add optional `worktree_mode` (`"persistent"` | `"ephemeral"`, default `"persistent"`) and `worktree_keep_paths` (`[]string`, optional relative paths preserved during `git clean`, e.g. `["node_modules", ".venv"]`) settings to `config.json`.
- Extend `internal/git.WorktreeManager` to manage persistent per-slot worktrees under `<UserCacheDir>/dumb-factory/<owner>-<repo>/slots/slot-<S>/`:
  - Acquire a per-slot lock file (preventing two concurrent `dumb-factory` processes on the same repository from colliding on the same slot directory).
  - Before each issue, fetch `origin/main`, abort any leftover merge/rebase/cherry-pick state, switch to detached `origin/main`, run `git reset --hard origin/main`, and run `git clean -fdx` (applying `-e <path>` exclusions for `worktree_keep_paths`).
  - Keep the persistent slot directory intact after the issue finishes (instead of deleting it), while still removing ephemeral worktrees when `worktree_mode == "ephemeral"` or for one-off named worktrees like `archive-milestone-<M>`.
- Wire `worktree_mode` and `worktree_keep_paths` into `main.go` and document both modes and large-repository tips in `docs/architecture.md` and `docs/tool-setup.md`.

## Capabilities

### New Capabilities
<!-- Extends existing runtime-workspace capability. -->

### Modified Capabilities
- `runtime-workspace`: Add persistent per-slot worktrees (`worktree_mode: "persistent"` default, `"ephemeral"` opt-in), inter-process slot locking, deterministic clean/reset between tasks, and optional `worktree_keep_paths` cache preservation.

## Impact

- `internal/config`: adds `WorktreeMode` (`"persistent"` | `"ephemeral"`) and `WorktreeKeepPaths` (`[]string`) with `EffectiveWorktreeMode()`.
- `internal/git`: adds persistent slot allocation, per-slot lockfile acquisition/release, and hard reset/clean with keep-path exclusions in `worktree.go` + `worktree_test.go`.
- `main.go`: passes `slot` index and mode/keep-paths into `WorktreeManager`.
- `docs/architecture.md`, `docs/tool-setup.md`.
