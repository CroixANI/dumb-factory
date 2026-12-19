# dumb-factory

`dumb-factory` is a terminal tool written in Go. It takes unblocked GitHub issues, runs a headless coding agent (for example `claude -p`) on each issue in its own git worktree, and opens a pull request. It monitors the PR until a human merges or closes it, and repeats. Several issues can run in parallel with `--slots`.

## Project principles

- **A human always merges.** `dumb-factory` never merges a PR and never enables auto-merge.
- **One factory per repository.** Only one factory runs for each repository among the processes that share one user state directory on one machine. Different repositories can run at the same time. Inside a repository, parallel slots work in isolated git worktrees.
- **One binary, standard library only.** The tool uses only the Go standard library. It ships as one binary that includes the dashboard UI.
- **Use the CLIs you already have.** Git, the GitHub CLI and your coder CLI are installed and authenticated on the host. The factory calls them instead of reimplementing them.
- **One writer keeps the history.** A single telemetry writer records run history outside the temporary worktrees, so cleaning up a worktree never loses it.

Current version: `0.0.6`.

## Prerequisites

- `git`.
- The GitHub CLI `gh`, authenticated, with access to the target repository.
- A coder CLI that runs headless and is authenticated: `claude`, `agy` (Antigravity) or `codex`.
- A local clone of the target repository. Run `dumb-factory` from inside it.
- A target repository prepared with a workflow skill, labels and templates: see [repo-setup.md](docs/repo-setup.md).
- Go 1.21 or later, only to build from source.

For token permissions and the optional reviewer CLI, see [tool-setup.md](docs/tool-setup.md#1-prerequisites).

## Quick Start

Build and install the binary from a clone of this repository. Then run it from a clone of the target repository.

```sh
# 1. In the dumb-factory clone: build and install.
cd /path/to/dumb-factory
CGO_ENABLED=0 go install .     # installs to $(go env GOBIN), or $(go env GOPATH)/bin
dumb-factory --help            # if not found, add that directory to PATH

# 2. In the target repository clone: run one batch.
cd /path/to/target-repo
dumb-factory --once --debug
```

`--once` is a real batch, not a dry run. It can create branches and open PRs on GitHub. With a `reviewer` configured, it also posts review comments. With lifecycle options enabled, it can also close Features and Milestones. It never merges a PR.

If no configuration file exists, the first run asks for the repository, coder, workflow skill and other settings. It saves them to `~/.config/dumb-factory/config.json`. `--debug` shows why each issue was picked or skipped.

After the first batch works, run from the target clone:

```sh
dumb-factory                        # continuous loop; stop with Ctrl+C
dumb-factory --slots 3              # up to 3 issues in parallel
dumb-factory --ui 127.0.0.1:8080    # also serve the live dashboard
```

The live dashboard has no authentication. Use a loopback address. See [Dashboard](docs/operations.md#dashboard).

All flags are listed in [CLI flags](docs/tool-setup.md#cli-flags).

## Exit codes

| Code | Meaning |
|---|---|
| `0` | No operational failure. This includes an empty batch, PRs merged by a human, a Draft handed off at `max_rounds`, or shutdown by signal without a prior failure. |
| `1` | Startup, discovery, a worker or idle reconciliation failed, or a provider ran out of quota. Any failure takes precedence, even in an empty batch. |
| `2` | Invalid command-line arguments. The factory exits before it loads the configuration. |

A `--once` batch that completes normally logs a last line, `completed single-batch run (--once); exiting`, with the counts and `exit_code`. A startup failure or a cancellation does not log it. Continuous mode retries failed issues after `poll_interval`. For the exact failure cases, see [Exit codes in `--once` runs](docs/architecture.md#parallel-slots--claim-tracking).

## How it works

1. Fetch open issues with `gh`. Skip `type:feature` issues, blocked issues and issues that an open PR already claims.
2. For each picked issue, create a detached worktree at `origin/main`, run the coder with your workflow skill and parse its JSON result.
3. Push the branch and open the PR from the host. With a `reviewer` configured, open it as a Draft and run bounded review and fix rounds.
4. Wait until a human merges or closes the PR, then remove the worktree. If review hands the Draft to a human, or a worker escalates, the factory releases the slot and removes the worktree without waiting.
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
