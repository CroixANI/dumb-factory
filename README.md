# dumb-factory

[![CI](https://github.com/CroixANI/dumb-factory/actions/workflows/ci.yml/badge.svg)](https://github.com/CroixANI/dumb-factory/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/CroixANI/dumb-factory)](https://github.com/CroixANI/dumb-factory/releases/latest)
[![License](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**Turn GitHub issues into pull requests with local AI coding agents.**
Run Claude Code, Codex or Antigravity in parallel Git worktrees. Optionally
automate review and fixes. You decide when to merge.

[First run](docs/first-run.md) · [Security](SECURITY.md) · [Roadmap](docs/roadmap.md) · [Contributing](CONTRIBUTING.md)

![Factory Panel design prototype in the light theme showing active slots, run counts, history and provider usage](docs/assets/dashboard-light.png)

*Factory Panel design prototype with an earlier layout. The dashboard now has Now, History and Usage sections, a bottom bar on phones, stage rails, waiting PRs, provider limits, task pages and release outcomes. See [Dashboard](docs/operations.md#dashboard).*

## Project principles

- **One factory per repository.** The lock applies to processes that share a user state directory on one machine.
- **Isolated work.** Each parallel slot uses its own Git worktree.
- **One binary.** The Go standard library powers the factory and its embedded dashboard. The factory uses Git, the GitHub CLI (`gh`) and your installed agent harnesses through their CLIs or supported protocols such as ACP.
- **Persistent history.** One writer saves run history outside temporary worktrees.

This branch may include unreleased changes. Check the [release notes](https://github.com/CroixANI/dumb-factory/releases) for your version.

## Prerequisites

- `git`.
- The GitHub CLI `gh`, authenticated, with access to the target repository.
- A coder CLI that runs headless and is authenticated: `claude`, `agy` (Antigravity) or `codex`.
- A local clone of the target repository. Run `dumb-factory` from inside it.
- A target repository prepared with a workflow skill, labels and templates: see [repo-setup.md](docs/repo-setup.md).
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

**Before starting:** `--once` runs a real batch. Agents can incur costs
and the host can create branches, PRs and comments. Optional lifecycle
actions can close features and milestones. The factory never merges a PR.
Public and internal repositories require [explicit approval](docs/first-run.md#public-issue-approval)
on this branch. Older releases may process unapproved work.

If no configuration file exists, the first run asks for the repository, coder, workflow skill and other settings. It saves them to `~/.config/dumb-factory/config.json`. `--debug` shows why each issue was picked or skipped.

After the first batch works, run from the target clone:

```sh
dumb-factory                        # continuous loop; Ctrl+C drains, a second Ctrl+C stops at once
dumb-factory --slots 3              # up to 3 issues in parallel
dumb-factory --ui 127.0.0.1:8080    # also serve the live dashboard
dumb-factory hub --ui 127.0.0.1:8090    # one overview of all your factories on this machine
```

By default each worker keeps its slot while its PR waits for merge. To try background monitoring, set `"slots": 2` and `"max_open_issue_prs": 3` in your configuration and run `dumb-factory` in continuous mode. After a verified Ready handoff, the freed slot can start another independent issue. See the [trial and rollback steps](docs/operations.md#bounded-ready-handoff).

With or without `--ui`, the factory writes a self-contained offline report, `dashboard.html`, next to its state. Both views have three sections: **Now** with slots, waiting PRs, provider status and limits and a Today summary; **History** with task and release outcomes; **Usage** with a daily trend, breakdowns and totals. Each task has its own page. Provider limit windows come from Claude runs and, in continuous mode, from background reads of Claude, Codex and, only when you list it, Antigravity. Antigravity reads are off by default because automated polling [may put your account at risk](docs/tool-setup.md#antigravity-limit-reads). Values that are not collected read `no data yet`. The views follow the system light or dark theme, have a switch to force either one and need no network access. The live dashboard has no authentication. Use a loopback address. See [Dashboard](docs/operations.md#dashboard).

`dumb-factory hub` is a separate read-only process. It works from any folder, needs no configuration, `git` or `gh`, and shows every factory that you run on this machine on one page: state, slots, today's runs and cost, and the provider limits once at the top. Each repository opens its live dashboard, or its saved report when the factory is stopped, through the same port. It has no authentication, so use a loopback address or a private network. See [Overview of all factories](docs/operations.md#overview-of-all-factories).

To continue an interrupted automated review, run `dumb-factory resume --pr 116` from the target checkout using its existing configuration. A running factory can accept the request into a worker slot. If the repository lock is free, the foreground command handles that PR through verified Ready and exits. See [Resume an interrupted review](docs/operations.md#resume-an-interrupted-review).

All flags are listed in [CLI flags](docs/tool-setup.md#cli-flags).

## Stopping the factory

The first Ctrl+C (`SIGINT`) or `SIGTERM` drains the factory. It starts no new issue, resume request, repair, retry, idle action or archive, and stops discovery, waits for merge or quota, outcome settlement and limit reads. Agent turns that already run finish within their usual time limits, such as `coder_timeout`, and deliver their results. Finished code becomes a PR, a Draft when a reviewer is configured, a finished review becomes its comment and a finished fix is pushed. The log, the live dashboard and the repository lock stay until the workers stop.

A second signal stops the running agents at once, runs bounded cleanup and exits with code `1`. Uncommitted edits stay in their worktree and commits on their local branch. The log names the path.

To continue a Draft or review that a stop left behind, run `dumb-factory resume --pr <number>`. A restart does not continue it on its own. See [Stopping and resuming](docs/operations.md#stopping-and-resuming).

## Exit codes

| Code | Meaning |
|---|---|
| `0` | The factory run had no operational failure, including a drain after the first signal. For `resume`, the scheduler accepted the request or the foreground run verified Ready. Scheduler acceptance acknowledges a reserved slot. For `hub`, it stopped after `SIGINT` or `SIGTERM`. |
| `1` | Startup, discovery, a worker or idle reconciliation failed, a provider ran out of quota, or a second signal forced the stop. For `resume`, this also covers declined or unconfirmed admission and a foreground run that stopped before verified Ready, even after a drain. For `hub`, the address is in use or the server failed. |
| `2` | Invalid command-line arguments. The factory exits before it loads the configuration. For `hub`, this includes a missing or malformed `--ui` address. |

A `--once` batch logs a last line after cleanup, `completed single-batch run (--once); exiting`, with the counts and `exit_code`. This includes a batch that a signal stopped. `stopped` counts work that the shutdown ended or left for `resume`, apart from `succeeded` and `failed`, and `shutdown` reads `none`, `drained` or `forced`. A startup failure does not log it. Continuous mode retries failed issues after `poll_interval`. For the exact failure cases, see [Exit codes in `--once` runs](docs/architecture.md#parallel-slots--claim-tracking).

## How it works

1. Fetch open issues with `gh`. Skip `type:feature` issues, blocked issues and issues that an open PR already claims.
2. Prepare an isolated worktree and issue branch. Run the coder with your workflow skill, verify its list of unstaged edits and commit those edits on the host.
3. Push the branch and open the PR from the host. With a `reviewer` configured, open it as a Draft and run bounded review and fix rounds.
4. By default, wait until a human merges or closes the PR, then remove the worktree. With bounded Ready handoff enabled, remove the worktree at handoff and monitor the PR in the background. If review hands the Draft to a human, or a worker escalates, the factory releases the slot and removes the worktree without waiting.
5. Optionally, after workers and monitored PRs drain, close completed Features, archive OpenSpec changes and close the release Milestone. All lifecycle options are off by default.

Both roles default to headless. An Antigravity coder can opt into ACP to keep issue context across review fixes. The reviewer runs independently, and archive jobs run headless. See [coder configuration](docs/tool-setup.md#opt-in-antigravity-acp-coding) and the [disposable coder trial](docs/operations.md#qualify-an-installed-acp-coder).

For changes that exceed Antigravity's 1 MiB headless review prompt limit, an ACP reviewer can inspect the pinned local diff on demand. A Draft can advance on ACP approval only after the host verifies complete inspection. See [reviewer setup](docs/tool-setup.md#opt-in-antigravity-acp-review), [review qualification results](docs/agy-acp-native-review.md) and [review recovery and rollback](docs/operations.md#acp-review-recovery-and-rollback).

## Documentation

- [Tool Setup & Configuration](docs/tool-setup.md): prerequisites, `config.json` reference, labels, logs, quota pauses and troubleshooting.
- [Repository Setup](docs/repo-setup.md): prepare a target repository (skills, templates, labels, `Blocked by` rules).
- [Operations Reference](docs/operations.md): repository lock, run history files and dashboard.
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
