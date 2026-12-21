# Proposal

## Why

In large repositories with heavy dependency trees or build caches (`node_modules`, Rust `target/`, .NET `bin`/`obj`, Python `.venv`), creating and deleting a brand-new `git worktree` for every single issue wastes disk I/O and forces cold rebuilds on every task. Supporting persistent per-slot worktrees that are cleanly reset between issues (while optionally preserving configured build/dependency cache paths) dramatically speeds up runs on large repositories while keeping ephemeral per-issue worktrees available as a fallback.

## What Changes

- Add optional `worktree_mode` (`"persistent"` | `"ephemeral"`, default `"persistent"`) and `worktree_keep_paths` (`[]string`, optional relative paths preserved during `git clean`, e.g. `["node_modules", ".venv"]`) settings to `config.json`.
- Extend `git.WorktreeManager` to manage persistent ordinary-issue worktrees under `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/slot-<S>/`. Use the scheduler's slot number and the existing repository lock for both modes.
- Before starting a new issue in an owned slot worktree, abort any leftover merge, rebase or cherry-pick, detach and reset to the commit resolved by the worktree manager, and run `git clean -fdx` with `-e <path>` exclusions for `worktree_keep_paths`.
- Retain the persistent directory after delivery finishes. Ephemeral ordinary issues continue to use `<runtimeDir>/worktrees/issue-<N>`. Standalone conflict repair, PR review resume and Milestone archival keep their separate per-run worktree lifecycles.
- Select the worktree mode in `internal/delivery` and document both modes and large-repository tips in `docs/architecture.md` and `docs/tool-setup.md`.

## Capabilities

### New Capabilities
<!-- Extends existing runtime-workspace capability. -->

### Modified Capabilities
- `runtime-workspace`: Add persistent per-slot worktrees (`worktree_mode: "persistent"` default, `"ephemeral"` opt-in), exclusive slot ownership, deterministic clean/reset between tasks, and optional `worktree_keep_paths` cache preservation.

## Impact

- `internal/config`: adds `WorktreeMode` (`"persistent"` | `"ephemeral"`) and `WorktreeKeepPaths` (`[]string`) with `EffectiveWorktreeMode()`.
- `internal/git`: adds persistent slot preparation and release with managed-path checks and hard reset/clean with keep-path exclusions.
- `internal/delivery`: selects the ordinary issue worktree using the slot already passed to `Delivery.RunIssue` and the configuration already supplied through `delivery.Options`. Passes the validated keep paths to each persistent preparation call.
- `main.go`, `internal/factory` and `internal/store`: reuse the existing composition, scheduler reservations and repository lock.
- `docs/architecture.md`, `docs/tool-setup.md`.
