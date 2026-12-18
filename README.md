# dumb-factory

A minimal, Go standard-library-only terminal orchestrator that picks unblocked GitHub issues, runs a headless coding agent (e.g. `claude -p`) for each in its own git worktree, waits for the resulting PRs to merge, and repeats. Several issues can run in parallel with `--slots`.

## Design principles

1. **One repository, one factory.** Different repositories can run their own factories simultaneously.
2. **Multiple slots per factory.** Increase `--slots` to process issues in parallel.
3. **One telemetry writer.** Slots send events to a single writer that owns shared state.
4. **Filesystem storage.** Keep JSON snapshots and JSONL events outside disposable worktrees.
5. **Zero external Go dependencies.** Use the standard library for both code and tests.
6. **Zero frontend dependencies.** Embed HTML, CSS and vanilla JavaScript in the executable.
7. **One self-contained binary.** Ship the factory and its UI together. The host supplies Git, GitHub CLI and the configured agent CLIs.

Version `0.0.5` supports parallel slots. The `0.0.6` line adds [one factory per repository](#repository-ownership); file-based telemetry and the dashboard are [planned for 0.0.6](docs/roadmap.md).

## How it works

1. Loads `~/.config/dumb-factory/config.json` (or runs interactive setup on first run).
2. Fetches open issues via `gh`, skips `type:feature` parent issues, issues missing optional `issue_label`, and issues already claimed by an open PR, and picks the lowest-numbered issues not blocked via GitHub `blockedBy` or `Blocked by #NNN` body text (up to the number of free `slots`).
3. For each picked issue, creates a detached `git worktree` at `origin/main` in a per-process runtime directory under the user cache dir (e.g. `~/.cache/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/worktrees/issue-<N>`).
4. Reads the configured `workflow_skill` file (e.g. `.agents/skills/implement-issue/SKILL.md`), appends the issue details and Milestone, and pipes the prompt to the headless coder running in that worktree.
5. Parses the structured JSON output (`{ status, prUrl, branch, summary }`), saves the full stdout/stderr transcript to `log_dir`, pushes the branch and opens the PR from the host (`Closes #N`, `--milestone`), polls it until it merges or closes, then removes the worktree.
6. Optionally, with a `reviewer` configured (`claude`, `antigravity`/`agy`, or `codex`, read-only): opens the PR as a Draft, posts a review comment per round, has the coder fix `request_changes` findings on the same branch (up to `max_rounds`, default 3), and runs `gh pr ready` on approval; otherwise leaves the Draft labeled `needs-human-review`.
7. Optionally, when all slots are idle (`auto_close_features`, `auto_close_milestone`, `auto_archive_openspec`; all `false` by default): closes `type:feature` issues whose child tasks are all closed, archives the Milestone's active OpenSpec changes through a reviewed `spec/archive-milestone-<M>` PR (`archive_skill`), and closes the completed `release/*` Milestone after that PR merges, which triggers the release workflow.

## Quick Start

```sh
go build -o dumb-factory .
./dumb-factory --once --debug   # run a single batch with verbose logs
./dumb-factory --slots 3        # continuous loop, up to 3 issues in parallel
```

Flags: `--config <path>`, `--debug`, `--once`, `--slots <n>` (overrides `slots` in config, default `1`).

### Exit codes

| Code | Meaning |
|---|---|
| `0` | A `--once` batch was empty, every PR merged, or review reached `max_rounds` and the Draft was handed off to a human (`needs-human-review`) with no operational failure. Also used when a run stops on `SIGINT`/`SIGTERM` before any `--once` failure. |
| `1` | Startup failed (config, setup, repository format, repository already owned by another local factory or lock error, runtime directory), or a `--once` batch had an operational failure: discovery failed, a worker failed (coder, publication, PR closed without merge), a technical failure was escalated to a human, or idle reconciliation failed. The code is `1` even if other workers succeeded. |
| `2` | Invalid command-line arguments (unknown flag, malformed value, `--slots` below `1`), before any configuration load or dispatch. |

`--once` never retries: it logs `completed single-batch run (--once); exiting` with `dispatched`, `succeeded`, `failed`, `discovery_failed`, `idle_failed` and `exit_code` as its last line. Continuous mode keeps retrying failed issues after `poll_interval`.

### Repository ownership

Only one factory runs per GitHub repository on a machine. Before it touches git, GitHub, worktrees or telemetry, in both continuous and `--once` mode, the factory takes a nonblocking exclusive OS lock (`flock` on Linux and macOS, `LockFileEx` on Windows) on:

| OS | Lock file |
|---|---|
| Linux | `$XDG_STATE_HOME/dumb-factory/<owner>/<repo>/factory.lock` (default `~/.local/state/...`) |
| macOS | `~/Library/Application Support/dumb-factory/<owner>/<repo>/factory.lock` |
| Windows | `%LocalAppData%\dumb-factory\<owner>\<repo>\factory.lock` |

- `<owner>` and `<repo>` are the lowercased `repo` from config. The checkout path, PID and slot do not matter, so a second clone of the same repository is refused, while `a-b/c` and `a/b-c` run side by side with their own slots.
- A duplicate logs `another dumb-factory process already owns this repository` and exits with code `1` before discovery or any change. Other lock errors (for example an unwritable state directory) also exit `1`, but do not claim that another factory is running.
- On contention only, the duplicate reads the owner's `state.json` (next to `factory.lock`) once and prints the last observation to stderr: snapshot age, PID, uptime, busy/total slots, each slot's issue or archive with provider, stage and elapsed time, and the dashboard address if enabled. It contacts no GitHub, starts no workers, binds no port and writes no files. Text fields are stripped of control characters and bounded; raw JSON, prompts and logs are never shown.
  - A heartbeat at most 30 seconds old is reported as recent. An older one adds a warning that the status may be stale; the owner keeps running and the duplicate still exits `1`.
  - A missing, unreadable, malformed, future-dated, stopped or other-repository snapshot is reported as `Status unavailable` without any of its details.
  - The snapshot never decides ownership. A heartbeat or PID cannot override a held lock, and a new invocation that acquires the lock starts normally even if a crashed process left a recent heartbeat.
- The lock is held until workers stop and the runtime directory is removed. The OS drops it when the process exits or crashes, so no manual cleanup is needed. The file stays in place and holds the last owner's PID for diagnostics only. Child processes (git, `gh`, coders) do not inherit the lock.
- Scope: processes of the same user state directory on one machine. There is no coordination between machines or between users with different state directories.

## Documentation

- [Architecture](docs/architecture.md) — system diagrams, execution lifecycle, automated Draft PR review, Feature/Milestone lifecycle automation, runtime directory and parallel slots, environment/GitHub requirements, headless constraints, and v2 extension points.
- [Tool Setup & Configuration](docs/tool-setup.md) — prerequisites, PAT permissions, `config.json` reference (nested `coder`/`reviewer`), CLI flags, logs, and troubleshooting.
- [Repository Setup](docs/repo-setup.md) — preparing a target repo (`.agents/skills/`, OpenSpec, Issue/PR templates, labels, and `Blocked by` conventions).
- [Roadmap](docs/roadmap.md) — planned release order and linked OpenSpec changes.
- [Release development](.agents/skills/release-development/SKILL.md) — maintainers can invoke `$release-development` in Codex or `/release-development` in Claude Code to audit this repository, review the code and propose the next release. The first run stops for scope approval.
- [AGENTS.md](AGENTS.md) — repository rules and mandatory pre-PR checks.

## Project Structure

```text
dumb-factory/
  main.go                      # CLI flags, logging, signal handling, worker pool
  review_loop.go               # Opt-in Draft PR review/fix loop and needs-human-review escalation
  lifecycle.go                 # Opt-in idle Feature/Milestone lifecycle reconciliation
  internal/
    config/                    # Config load/save, nested coder/reviewer config, lifecycle flags, setup
    git/                       # Per-process runtime dir, issue and named git worktrees
    github/                    # Issues, blockedBy, open-PR claims, Feature/Milestone lifecycle
    runner/                    # Coder subprocess, host PR publishing/review helpers, PR watcher
      reviewer.go              # Reviewer interface and read-only claude/agy/codex adapters
  .agents/skills/
    implement-issue/           # Workflow skill for issue coders
    review-pr/                 # Read-only review rubric and verdict JSON contract
    archive-milestone/         # Archive skill: sync and archive OpenSpec changes for a Milestone
    openspec*/                 # OpenSpec skills
  docs/                        # Architecture, tool setup, and repo setup guides
  openspec/                    # OpenSpec configuration, specs, and changes
```

## Releases

Cross-platform binaries (Linux, macOS, Windows) and `SHA256SUMS.txt` are published automatically by [.github/workflows/release.yml](.github/workflows/release.yml) when closing a `release/X.Y.Z` Milestone (with `0` open issues) or pushing a `release/X.Y.Z` tag.
