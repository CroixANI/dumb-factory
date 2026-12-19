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

Version `0.0.6` supports parallel slots and adds [one factory per repository](#repository-ownership), file-based [run history](#run-history-and-recovery) and the [progress and cost dashboard](#dashboard) (`dashboard.html`, plus an optional live view with `--ui`).

## How it works

1. Loads `~/.config/dumb-factory/config.json` (or runs interactive setup on first run).
2. Fetches open issues via `gh`, skips `type:feature` parent issues, issues missing optional `issue_label`, and issues already claimed by an open PR, and picks the lowest-numbered issues not blocked via GitHub `blockedBy` or `Blocked by #NNN` body text (up to the number of free `slots`).
3. For each picked issue, creates a detached `git worktree` at `origin/main` in a per-process runtime directory under the user cache dir (e.g. `~/.cache/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/worktrees/issue-<N>`).
4. Reads the configured `workflow_skill` file (e.g. `.agents/skills/implement-issue/SKILL.md`), appends the issue details and Milestone, and pipes the prompt to the headless coder running in that worktree.
5. Parses the structured JSON output (`{ status, prUrl, branch, summary }`), saves the full stdout/stderr transcript to `log_dir`, pushes the branch and opens the PR from the host (`Closes #N`, `--milestone`), polls it until it merges or closes, then removes the worktree.
6. Optionally, with a `reviewer` configured (`claude`, `antigravity`/`agy`, or `codex`, read-only): opens the PR as a Draft, posts a review comment per round, has the coder fix `request_changes` findings on the same branch (up to `max_rounds`, default 3), and runs `gh pr ready` on approval; otherwise leaves the Draft labeled `automation-stopped`.
7. Optionally, when all slots are idle (`auto_close_features`, `auto_close_milestone`, `auto_archive_openspec`; all `false` by default): closes `type:feature` issues whose child tasks are all closed, archives the Milestone's active OpenSpec changes through a reviewed `spec/archive-milestone-<M>` PR (`archive_skill`), and closes the completed `release/*` Milestone after that PR merges, which triggers the release workflow.

## Quick Start

```sh
go build -o dumb-factory .
./dumb-factory --once --debug   # run a single batch with verbose logs
./dumb-factory --slots 3        # continuous loop, up to 3 issues in parallel
./dumb-factory --ui 127.0.0.1:8080   # also serve the live dashboard
```

Flags: `--config <path>`, `--debug`, `--once`, `--slots <n>` (overrides `slots` in config, default `1`), `--ui <host:port>` (serve the live [dashboard](#dashboard); default: no port is opened).

### Exit codes

| Code | Meaning |
|---|---|
| `0` | A `--once` batch was empty, every PR merged, or review reached `max_rounds` and the Draft was handed off to a human (`automation-stopped`) with no operational failure. Also used when a run stops on `SIGINT`/`SIGTERM` before any `--once` failure. |
| `1` | Startup failed (config, setup, repository format, repository already owned by another local factory or lock error, missing checkout, missing or mismatched `origin` URLs, runtime directory), or a `--once` batch had an operational failure: discovery failed, a worker failed (coder, publication, PR closed without merge), a technical failure was escalated to a human, or idle reconciliation failed. The code is `1` even if other workers succeeded. |
| `2` | Invalid command-line arguments (unknown flag, malformed value, `--slots` below `1`), before any configuration load or dispatch. |

`--once` never retries: it logs `completed single-batch run (--once); exiting` with `dispatched`, `succeeded`, `failed`, `discovery_failed`, `idle_failed`, `quota_exhausted` and `exit_code` as its last line after telemetry, runtime and lock cleanup. Continuous mode keeps retrying failed issues after `poll_interval`.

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

### Run history and recovery

After taking the lock, and before the first dispatch, the factory starts one telemetry writer for the repository. Every worker slot, review round, fix, conflict repair, merge wait and archive sends its updates to it, and it stores them next to `factory.lock` under `<owner>/<repo>/` of the state directory (private: `0700` directories, `0600` files):

| File | Content |
|---|---|
| `runs/<run-id>/run.json` | Versioned summary of one run: issue or archive identity, milestone, slot, branch, PR, stage, status, timestamps and its steps. |
| `runs/<run-id>/events.jsonl` | Timestamped stage, progress and step events of that run. |
| `provider-events.jsonl` | Sanitized provider quota transitions (`paused`, `deadline_extended`, `probe`, `recovered`) with the affected slots. |
| `state.json` | Heartbeat snapshot of the process and its slots, refreshed every 10 seconds even while idle. |

- **One run per attempt.** Each attempt on an issue, including a retry of the same issue or a reused slot, has its own run ID. The run moves through `preparing_worktree`, `coding`, `publishing_pr`, `reviewing`, `fixing`, `waiting_merge` and `archiving` and ends as `completed`, `escalated` or `failed`. A run stopped by shutdown is `interrupted` and keeps its last stage.
- **Steps are correlated.** Every harness invocation is a step with `blueprint_id` (`builtin-issue` or `builtin-archive`), `stage_id` (`implementation`, `review`, `fix`, `conflict-repair`, `archive`, `merge-wait`), `worker_id` (`coder`, `reviewer`, `host`), a one-based `attempt` within the run and stage, and the review `round`. Its events carry the same identifiers. Waiting for the merge is a `host` step that excludes the repairs and reviews done meanwhile.
- **Quota pauses.** A shared pause is one provider transition and never ends a run. Each affected slot keeps its run, stage and review round. The invocation after the pause is a new attempt of the same stage and round. The time spent waiting for the provider is stored as `wait_ms` on that step, apart from its execution `duration_ms`. Under `--once` the exhausted provider is recorded as one `paused` transition with its reset time.
- **Unknown is not zero.** Tokens, cost and turns that a provider does not report stay unknown. Aggregates report how many invocations were measured out of those eligible, so a measured `0` USD differs from a missing value. Host steps do not count as invocations for metric coverage.
- **Recovery after a crash.** At startup the factory reads the stored summaries once. Runs left unfinished become `interrupted` (and are never shown as active slots), an incomplete final event line is ignored, and an unreadable summary is skipped with a warning. Statistics are rebuilt from valid summaries only, so no step is counted twice. Earlier provider pauses stay visible as history; a pause is never restored, so a restarted factory probes the provider itself.
- **Telemetry never blocks work.** The writer uses a bounded queue and coalesces progress. If storage fails or the queue fills, the factory logs a warning (once per failure streak) and keeps processing issues. If telemetry cannot start at all, it logs `telemetry disabled` and runs without history.
- **Shutdown.** After the workers stop, the writer drains its queue, publishes a final `stopped` snapshot and only then are the runtime directory removed and the lock released.

### Dashboard

The telemetry writer also renders one self-contained dashboard from the same snapshots: active slots with their stage and progress, recent runs with PR links and transcript paths, cost, token and duration cards with metric coverage (measured out of eligible invocations; unknown is shown as unknown, not `0`), and provider quota pauses. HTML, CSS and JavaScript are embedded in the binary, so no network access, CDN or build step is needed.

| View | How to get it | Content |
|---|---|---|
| Offline file | Always: `dashboard.html` next to `state.json` (`<state>/dumb-factory/<owner>/<repo>/dashboard.html`) | A timestamped snapshot. Open it from disk, even when the factory is stopped. |
| Live page and API | Only with `--ui <host:port>`, for example `--ui 127.0.0.1:8080`: `GET /` and read-only JSON at `GET /api/status` | The same data. The page polls every 5 seconds and counts down to the next attempt of a paused provider. |

- **No port by default.** Without `--ui` the factory binds nothing. With `--ui` it binds exactly the address you give, after taking the repository lock, so a duplicate launch never opens a port. There is no authentication: use a loopback address such as `127.0.0.1:8080`, because an address like `:8080` listens on every interface. Give each repository you run at the same time its own address. A malformed address exits with code `2`. The bound address is stored in `state.json` and shown in a duplicate launch's status report.
- **Freshness.** The file is written atomically (temporary file and rename) at startup and after every recorded change: a run starting, a stage or step transition, a progress note, a provider pause or recovery and the final `stopped` snapshot. The 10-second heartbeat refreshes only `state.json`, not the HTML, so an idle or waiting factory shows the time of its last change. The page's `generated at` time and the heartbeat in `state.json` tell a stale view from a stopped factory. An offline file never implies live recovery: it lists pauses with the time they were observed and their absolute deadlines.
- **Private output.** Both views are escaped and carry the path of each transcript, never its content, and no prompts or raw harness output.
- **Failures never stop work.** If `dashboard.html` cannot be written, or the `--ui` address cannot be bound (for example it is in use), the factory logs one warning per failure streak (or an error for the bind) and keeps processing issues with the remaining view. Telemetry history is unaffected. If telemetry itself is disabled, `--ui` is ignored with a warning.
- **Shutdown.** On `SIGINT`, `SIGTERM` or the end of a `--once` batch the workers drain first. Then the live server stops (in-flight requests get 5 seconds), the writer drains and writes the final snapshot and `dashboard.html`, and only then are the runtime directory removed and the repository lock released.

## Documentation

- [Architecture](docs/architecture.md) — system diagrams, execution lifecycle, automated Draft PR review, Feature/Milestone lifecycle automation, runtime directory and parallel slots, environment/GitHub requirements, headless constraints, and v2 extension points.
- [Tool Setup & Configuration](docs/tool-setup.md) — prerequisites, PAT permissions, `config.json` reference (nested `coder`/`reviewer`), CLI flags, logs, and troubleshooting.
- [Repository Setup](docs/repo-setup.md) — preparing a target repo (`.agents/skills/`, OpenSpec, Issue/PR templates, labels, and `Blocked by` conventions).
- [Historical architecture review](docs/architecture-review.md) — a snapshot and proposed refactoring plan; check current code before scheduling its findings.
- [Roadmap](docs/roadmap.md) — planned release order and linked OpenSpec changes.
- [Release development](.agents/skills/release-development/SKILL.md) — maintainers can invoke `$release-development` in Codex or `/release-development` in Claude Code to audit this repository, review the code and propose the next release. The first run stops for scope approval.
- [AGENTS.md](AGENTS.md) — repository rules and mandatory pre-PR checks.

## Project Structure

```text
dumb-factory/
  main.go                      # CLI flags, logging, signal handling, telemetry startup, wiring, exit codes
  delivery_wiring.go           # Maps internal/delivery results to internal/factory results
  dashboard_wiring.go          # Offline and live dashboard feed fed by the telemetry writer
  release_wiring.go            # Maps internal/release idle results to internal/factory results
  internal/
    config/                    # Config load/save, nested coder/reviewer config, lifecycle flags, setup
    delivery/                  # Issue and archive delivery: worker, publication, review loop, merge monitor, conflict repair, quota gate, run trace
    factory/                   # Worker pool coordinator and issue selection: dispatch, cooldowns, --once report, idle coordination
    git/                       # Per-process runtime dir, issue and named git worktrees
    github/                    # Issues, blockedBy, open-PR claims, Feature/Milestone lifecycle
    release/                   # Opt-in idle Feature/Milestone reconciliation: closure, eligibility, cooldowns, archive orchestration
    runner/                    # Coder subprocess, host PR publishing/review helpers, PR watcher
      reviewer.go              # Reviewer interface and read-only claude/agy/codex adapters
    scheduling/                # Pure issue-selection policies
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
