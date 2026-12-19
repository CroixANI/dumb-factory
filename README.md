# dumb-factory

`dumb-factory` is a terminal tool written in Go. It takes unblocked GitHub issues, runs a headless coding agent (for example `claude -p`) on each issue in its own git worktree, and opens a pull request. It then waits for the PR to merge and repeats. Several issues can run in parallel with `--slots`.

**Safety contract.** `dumb-factory` never merges a PR and never enables auto-merge. A human always merges. Only one factory runs for each repository on a machine.

Current version: `0.0.6`. The factory uses only the Go standard library. It ships as one binary that includes the dashboard UI.

## Prerequisites

- `git`.
- The GitHub CLI `gh`, authenticated, with access to the target repository.
- A coder CLI that runs headless and is authenticated: `claude`, `agy` (Antigravity) or `codex`.
- A local clone of the target repository. Run `dumb-factory` from inside it.
- A target repository prepared with a workflow skill, labels and templates: see [repo-setup.md](docs/repo-setup.md).
- Go 1.21 or later, only to build from source.

For token permissions and the optional reviewer CLI, see [tool-setup.md](docs/tool-setup.md#1-prerequisites).

## Quick Start

```sh
go build -o dumb-factory .
./dumb-factory --once --debug
```

On the first run, `dumb-factory` asks for the repository, coder, workflow skill and other settings. It saves them to `~/.config/dumb-factory/config.json`. The `--once` flag processes one batch and exits, so it is the safest first run. `--debug` shows why each issue was picked or skipped.

After a successful first run:

```sh
./dumb-factory                        # continuous loop; stop with Ctrl+C
./dumb-factory --slots 3              # up to 3 issues in parallel
./dumb-factory --ui 127.0.0.1:8080    # also serve the live dashboard
```

The live dashboard has no authentication. Use a loopback address. See [Dashboard](docs/operations.md#dashboard).

## Command-line flags

| Flag | Meaning |
|---|---|
| `--config <path>` | Configuration file. Default: `~/.config/dumb-factory/config.json`. |
| `--debug` | Verbose logs. |
| `--once` | Process one batch of up to `slots` issues and exit. Do not retry. |
| `--slots <n>` | Parallel worker slots. Overrides `slots` in the configuration (default `1`). Must be `1` or more. |
| `--ui <host:port>` | Serve the live dashboard and `/api/status`. Default: no port is opened. |

## Exit codes

| Code | Meaning |
|---|---|
| `0` | A `--once` batch was empty, every PR merged, or review reached `max_rounds` and a human took over the Draft (`automation-stopped`), with no operational failure. Also used when `SIGINT` or `SIGTERM` stops a run before any `--once` failure. |
| `1` | Startup failed (configuration, setup, repository format, another local factory owns the repository, lock error, missing checkout, missing or mismatched `origin` URL, runtime directory). Also used when a `--once` batch had an operational failure: discovery failed, a worker failed (coder, publication, PR closed without merge), a technical failure was escalated to a human, or idle reconciliation failed. Other workers may have succeeded. |
| `2` | Invalid command-line arguments (unknown flag, malformed value, `--slots` below `1`). The factory exits before it loads the configuration. |

`--once` logs a last line, `completed single-batch run (--once); exiting`, with the counts and `exit_code`. Continuous mode retries failed issues after `poll_interval`.

## How it works

1. Fetch open issues with `gh`. Skip `type:feature` issues, blocked issues and issues that an open PR already claims.
2. For each picked issue, create a detached worktree at `origin/main`, run the coder with your workflow skill and parse its JSON result.
3. Push the branch and open the PR from the host. With a `reviewer` configured, open it as a Draft and run bounded review and fix rounds.
4. Wait until a human merges or closes the PR. Remove the worktree.
5. Optionally, when all slots are idle, close completed Features, archive OpenSpec changes and close the release Milestone. All lifecycle options are off by default.

See [architecture.md](docs/architecture.md) for diagrams and details.

## Documentation

- [Tool Setup & Configuration](docs/tool-setup.md): prerequisites, `config.json` reference, labels, logs, quota pauses and troubleshooting.
- [Repository Setup](docs/repo-setup.md): prepare a target repository (skills, templates, labels, `Blocked by` rules).
- [Operations Reference](docs/operations.md): repository lock, run history files and dashboard.
- [Architecture](docs/architecture.md): design principles, diagrams, lifecycle, package structure and limitations.
- [Roadmap](docs/roadmap.md): release history and planned releases.
- [Open Factory Spec and dumb-factory](docs/open-factory-spec.md): design reference for planned blueprints.
- [Historical architecture review](docs/architecture-review.md): a snapshot and refactoring plan. Check the current code before you schedule its findings.
- [Release development skill](.agents/skills/release-development/SKILL.md): maintainers run `$release-development` in Codex or `/release-development` in Claude Code to audit the repository and propose the next release.
- [AGENTS.md](AGENTS.md): repository rules and required checks before a PR.

## Releases

[.github/workflows/release.yml](.github/workflows/release.yml) publishes binaries for Linux, macOS and Windows with `SHA256SUMS.txt`. It runs when a `release/X.Y.Z` Milestone closes with `0` open issues, or when a `release/X.Y.Z` tag is pushed.
