# dumb-factory

[![CI](https://github.com/CroixANI/dumb-factory/actions/workflows/ci.yml/badge.svg)](https://github.com/CroixANI/dumb-factory/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/CroixANI/dumb-factory)](https://github.com/CroixANI/dumb-factory/releases/latest)
[![License](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**Turn GitHub issues into pull requests with local AI coding agents.**
Run Claude Code, Codex or Antigravity in parallel Git worktrees. Optionally
automate review and fixes. You decide when to merge.

[First run](docs/first-run.md) · [Security](SECURITY.md) · [Roadmap](docs/roadmap.md) · [Contributing](CONTRIBUTING.md)

![Factory Panel design prototype in the light theme showing active slots, run counts, history and provider usage](docs/assets/dashboard-light.png)

*Design prototype with an earlier layout. See [Dashboard](docs/dashboard.md) for the current sections.*

## Project principles

- **One factory per repository.** The lock applies to processes that share a user state directory on one machine.
- **Isolated work.** Each parallel slot uses its own Git worktree.
- **One binary.** The Go standard library powers the factory and its embedded dashboard. The factory uses Git, the GitHub CLI (`gh`) and your installed agent harnesses through their CLIs or supported protocols such as ACP.
- **Persistent history.** One writer saves run history outside temporary worktrees.

This branch may include unreleased changes. Check the [release notes](https://github.com/CroixANI/dumb-factory/releases) for your version.

## Prerequisites

- `git`, and the GitHub CLI `gh` authenticated with access to the target repository.
- A headless coder CLI, authenticated: `claude`, `agy` (Antigravity) or `codex`.
- A local clone of the target repository. Run `dumb-factory` from inside it.
- GitHub issues for the factory to take. The repository needs no factory files: built-in skills cover implementation, review, fixes and conflict repair. See [repo-setup.md](docs/repo-setup.md) for labels, optional skill overrides and OpenSpec.
- The build and test tools of the target repository, if you declare its [setup commands and checks](docs/tool-setup.md#repository-commands).
- Go 1.21 or later, only to build from source.

For token permissions and the optional reviewer CLI, see [tool-setup.md](docs/tool-setup.md#1-prerequisites).

## Quick Start

Download a [release](https://github.com/CroixANI/dumb-factory/releases/latest)
or build from a clone of this repository. These commands do not run agents.

```sh
CGO_ENABLED=0 go install .
dumb-factory --help
```

Follow the [first-run guide](docs/first-run.md) to prepare a disposable
repository, one reviewed task and a separate configuration file.

**Before you start:** `--once` runs a real batch. Agents can incur costs, and
the host can create branches, PRs and comments. Optional lifecycle actions can
close features and milestones. The factory never merges a PR. Public and
internal repositories require [explicit approval](docs/first-run.md#public-issue-approval)
on this branch. Older releases may process unapproved work.

If no configuration file exists, the first run asks for the repository, coder, an optional skill path and other settings, and saves them to `~/.config/dumb-factory/config.json`. `--debug` shows why each issue was picked or skipped.

Add the repository's own commands to the configuration, so the host checks each change before it publishes it. For a Node.js repository:

```json
{
  "repository": {
    "setup_commands": [["npm", "ci"]],
    "checks": [
      { "name": "lint", "run": ["npm", "run", "lint"] },
      { "name": "test", "run": ["npm", "test"] }
    ]
  }
}
```

Each command is an argument array that starts without a shell. A check that fails goes back to the coder for at most two repairs. Setup commands and checks run on your machine with your account. See [Repository commands](docs/tool-setup.md#repository-commands) for a complete configuration and [Coder settings per issue](docs/tool-setup.md#coder-settings-per-issue) for `model:` and `effort:` labels.

After the first batch works, run from the target clone:

```sh
dumb-factory                          # continuous loop
dumb-factory --slots 3                # up to 3 issues in parallel
dumb-factory --ui 127.0.0.1:8080      # also serve the live dashboard
dumb-factory hub --ui 127.0.0.1:8090  # one overview of all your factories on this machine
dumb-factory resume --pr 116          # continue an interrupted automated review
dumb-factory archive --feature 614 --change add-thing  # archive a completed Feature's OpenSpec changes
```

| Command | What it does | Details |
|---|---|---|
| `--once` | Processes one batch and exits. | [CLI flags](docs/tool-setup.md#cli-flags) |
| `--ui <host:port>` | Serves the live dashboard. Without it, the factory writes an offline `dashboard.html` only. It has no authentication, so use a loopback address. | [Dashboard](docs/dashboard.md) |
| `hub --ui <host:port>` | Read-only overview and statistics of all factories of the current user. Optional: `--time-zone` and `--quiet-hours`. Needs no configuration, `git` or `gh`. | [Overview](docs/hub.md) |
| `resume --pr <n>` | Continues an interrupted review through verified Ready. | [Resume](docs/operations.md#resume-an-interrupted-review) |
| `switch`, `reload` | Change the coder and the reviewer of a running factory without a restart. `dumb-factory agents` shows the current settings. | [Change the agents](docs/operations.md#change-the-agents) |
| `archive --feature <n>` | Opens one archive PR for the OpenSpec changes of a completed Feature without a release Milestone. Stop the running factory first. | [Feature archive](docs/operations.md#archive-a-completed-feature) |

By default each PR keeps its slot until it is merged or closed. After a restart, open Ready PRs of the factory [take slots](docs/operations.md#ready-prs-and-slots) before new issues. To free the slot after a verified Ready handoff, set `"slots": 2` and `"max_open_issue_prs": 3`. See [bounded Ready handoff](docs/operations.md#bounded-ready-handoff).

## Stopping the factory

The first Ctrl+C (`SIGINT`) or `SIGTERM` drains the factory. It starts no new work. Agent turns that already run finish within their usual time limits and deliver their results: finished code becomes a PR (a Draft when a reviewer is configured), a finished review becomes its comment and a finished fix is pushed. A second signal during this work stops the running agents at once, and the factory exits with code `1`. Uncommitted edits stay in their worktree and the log names the path. A restart does not continue a Draft that a stop left behind. Use `dumb-factory resume --pr <number>`. See [Stopping and resuming](docs/operations.md#stopping-and-resuming).

## Exit codes

| Code | Meaning |
|---|---|
| `0` | No operational failure. This includes an empty `--once` batch, a Draft handed off at `max_rounds`, and a drain after the first signal. For `resume`, the scheduler accepted the request or the foreground run verified Ready. For `hub`, it stopped after `SIGINT` or `SIGTERM`. For `archive`, the PR was published or reused, or there was no work. |
| `1` | Startup, discovery, a worker or idle reconciliation failed, a provider ran out of quota, or a second signal forced the stop. For `resume`, this also covers declined or unconfirmed admission and a run that stopped before verified Ready. For `hub`, the address is in use or the server failed. For `archive`, this covers a held repository lock, an ineligible Feature, a missing `--change`, a handoff and a failed publication. |
| `2` | Invalid command-line arguments. The factory exits before it loads the configuration. For `hub`, this includes a missing or malformed `--ui` address. |

A `--once` batch logs a last line after cleanup, `completed single-batch run (--once); exiting`, with the counts, `stopped`, `shutdown` (`none`, `drained` or `forced`) and `exit_code`. A startup failure does not log it. Continuous mode retries failed issues after `poll_interval`. For the exact failure cases, see [Parallel Slots & Claim Tracking](docs/architecture.md#parallel-slots--claim-tracking).

## How it works

1. Fetch open issues with `gh`. Skip `type:feature` issues, blocked issues and issues that an open PR already claims.
2. Prepare an isolated worktree and issue branch, and run the declared setup commands. Run the coder with the resolved skill, verify its list of unstaged edits and commit those edits on the host.
3. Run the declared checks on that commit. Push the branch and open the PR from the host. With a `reviewer` configured, open it as a Draft and run bounded review and fix rounds.
4. By default, wait until a human merges or closes the PR, then remove the worktree. With bounded Ready handoff, remove the worktree at handoff and monitor the PR in the background. If review hands the Draft to a human, or a worker escalates, the factory releases the slot and removes the worktree without waiting.
5. Optionally, after workers and monitored PRs drain, close completed Features, archive OpenSpec changes and close the release Milestone. All lifecycle options are off by default.

Coder and reviewer default to headless. An Antigravity coder or reviewer can opt into ACP: see [coder configuration](docs/tool-setup.md#opt-in-antigravity-acp-coding), [reviewer setup](docs/tool-setup.md#opt-in-antigravity-acp-review) and [review qualification results](docs/agy-acp-native-review.md).

## Documentation

- [First run](docs/first-run.md): try the factory in a disposable repository.
- [Tool Setup & Configuration](docs/tool-setup.md): prerequisites, `config.json` reference, labels, logs, quota pauses and troubleshooting.
- [Repository Setup](docs/repo-setup.md): prepare a target repository (optional skills, templates, labels, `Blocked by` rules).
- [Operations Reference](docs/operations.md): repository lock, repository commands at run time, run history, recovery and resume.
- [Dashboard](docs/dashboard.md): offline and live views, metrics and `/api/status`.
- [Overview of all factories](docs/hub.md): `dumb-factory hub` and repository dashboards through it.
- [Architecture](docs/architecture.md): design principles, diagrams, lifecycle, package structure and limitations.
- [Roadmap](docs/roadmap.md): release history, planned releases and deferred work.
- [Open Factory Spec and dumb-factory](docs/open-factory-spec.md): design reference for planned blueprints.
- [Release development skill](.agents/skills/release-development/SKILL.md): maintainers run `$release-development` in Codex or `/release-development` in Claude Code to audit the repository and propose the next release.
- [AGENTS.md](AGENTS.md): repository rules and required checks before a PR.

## Releases

[.github/workflows/release.yml](.github/workflows/release.yml) publishes binaries for Linux, macOS and Windows with `SHA256SUMS.txt`. It runs when a `release/X.Y.Z` Milestone closes with `0` open issues, or when a `release/X.Y.Z` tag is pushed.

## Community and license

Pull requests from forks are welcome without a linked issue. Only the owner
and invited collaborators can create issues for the project’s work queue.

Read [Contributing](CONTRIBUTING.md), the [Code of Conduct](CODE_OF_CONDUCT.md)
and the [security policy](SECURITY.md). Distributed under [MIT](LICENSE)
with [third-party notices](THIRD_PARTY_NOTICES.md).

[Release 0.0.7](https://github.com/CroixANI/dumb-factory/blob/release/0.0.7/LICENSE)
was published under Apache-2.0.
