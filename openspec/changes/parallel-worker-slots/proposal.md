# Proposal

## Why

`dumb-factory` currently executes a single issue at a time directly in the repository's main working tree, leaving independent unblocked tasks waiting serially and preventing safe multi-process operation across repositories. Adding configurable parallel worker slots backed by isolated per-process git worktrees unlocks concurrent issue execution while keeping PR volume bounded and preventing duplicate work across restarts.

## What Changes

- Add a `slots` integer setting to `~/.config/dumb-factory/config.json` (default `1`) and a `--slots` CLI flag override, with no additional directory path fields in config.
- Introduce a cross-platform per-process runtime directory under `os.UserCacheDir()/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/` with a `worktrees/` subdirectory (and structured for future sibling directories such as `progress/`), isolating concurrent processes and repositories without polluting target repos.
- Run each active issue inside a dedicated detached `git worktree` (`origin/main`), cleaning up worktrees automatically on PR merge, PR close, coder failure/timeout, or graceful shutdown, and pruning stale worktree metadata on startup.
- Replace the sequential main loop with a bounded worker pool of size `slots` where each slot stays occupied until its PR merges or closes, failed issues get a cooldown without affecting other slots, `--once` processes a single batch of up to `slots` issues, and `SIGINT`/`SIGTERM` cleanly cancels workers and removes active worktrees.
- Prevent duplicate issue pickup both in-memory across concurrent slots and across process restarts by skipping open issues that already have an open linked PR on GitHub (`closingIssuesReferences`, `Closes/Fixes/Resolves #N`, or `issue-<N>` branch naming).
- Include the issue's Milestone in the coder prompt and update `.agents/skills/implement-issue/SKILL.md` so the coder works safely inside a detached worktree and sets both Milestone (`--milestone`) and Development closing links (`Closes #<N>`) when opening pull requests.

## Capabilities

### New Capabilities
- `runtime-workspace`: Cross-platform per-process runtime directory layout under `os.UserCacheDir()` and isolated `git worktree` lifecycle management (`prepare`, `cleanup`, startup `prune`).
- `worker-pool`: Configurable concurrent worker pool (`slots` config + `--slots` flag), slot occupancy through PR completion, per-issue failure cooldown, `--once` batch mode, per-slot logging/stderr isolation, and graceful shutdown.
- `issue-claim-tracking`: Duplicate-work prevention via in-memory active claims and open-PR detection on GitHub, plus Milestone propagation to the coder prompt and worktree/PR metadata rules in the workflow skill.

### Modified Capabilities
<!-- No existing specs exist under openspec/specs/ yet. -->

## Impact

- `internal/config`: adds optional `Slots int` field (`slots`) and `EffectiveSlots()` helper; updates interactive setup and tests.
- `internal/git` (new package): manages per-process runtime directory and `git worktree` lifecycle (`Prepare`, `Cleanup`, `Prune`) using Go stdlib `os/exec` and `os.UserCacheDir()`.
- `internal/github`: adds issue `Milestone` metadata, fetches open PRs (`closingIssuesReferences`, `body`, `headRefName`) to identify already-claimed issues, and supports selecting multiple unblocked issues while excluding active/cooldown issue numbers.
- `internal/runner`: adds optional `StreamStderr` control on `SubprocessCoder` so parallel runs avoid interleaving raw coder stderr in the terminal while preserving full per-run log files.
- `main.go`: adds `--slots` flag, runtime directory lifecycle, bounded worker pool orchestration, per-slot loggers, per-issue cooldowns, Milestone in prompt, and graceful `wg.Wait()` shutdown.
- `.agents/skills/implement-issue/SKILL.md` and `docs/`: document detached worktree branching, `--milestone` + `Closes #<N>` PR linking, and `slots` configuration/architecture.
