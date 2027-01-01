# dumb-factory Roadmap

This document owns the release order and public summaries. [Agent runtime direction](agent-runtime.md) explains the migration. OpenSpec defines acceptance criteria for individual changes.

## Public roadmap

Only released features are available today. Later targets can move as we validate each integration.

<!-- public-roadmap:start -->
| Target | Status | What users gain |
| --- | --- | --- |
| 0.0.6 | Released | Follow live progress, token usage, costs and provider pauses in a local dashboard. |
| 0.0.7 | Released | Review large pull requests with Antigravity and keep incomplete reviews in Draft. |
| 0.0.8 | Released | Let Antigravity continue coding through review fixes in a managed session. |
| 0.0.9 | Released | Start independent work while completed PRs wait for human review. |
| 0.0.10 | Released | Inspect live slots, task history, review rounds, release outcomes, usage and provider limits in light and dark themes. |
| 0.0.11 | Released | Stop taking new work immediately and let agents in every slot finish and save their results. See every local factory on one page. |
| 0.0.12 | Released | Use built-in skills, choose a coder model and effort per issue, and define repository setup commands and checks. Compare costs and delivery times across factories. |
| 0.0.13 | Next | Follow Codex sessions with structured progress and token counts. See token usage and reported costs for your own Claude Code and Codex sessions by pull request or release. |
| 0.0.14 | Planned | See the tokens of your own Antigravity sessions next to factory work. See on each pull request whether the factory rates it as low risk. |
| 0.0.15 | Planned | Track Claude Code sessions and tool activity through hooks. |
| 0.0.16 | Planned | Reuse workspaces and dependency caches safely across tasks. |
| 0.0.17 | Planned | Trace agent work and compare instruction versions. |
| 0.1.0 | Planned | Define workflows with agent roles, automated steps and human approval gates. |
| 0.1.x | Exploring | Compare delivery time, cost and defects and evaluate agents on repeatable tasks. Let the factory merge low-risk pull requests if you opt in. |
| 0.2.0 | Planned | See available releases in the dashboard and install manually with SHA-256 verification. |
| 0.2.1 | Planned | Run the factory continuously on Linux with an optional systemd user service. |
| 0.2.7 | Planned | Check your factories from a phone on a read-only site that you deploy yourself. |
<!-- public-roadmap:end -->

The website can extract the table between the public-roadmap markers at build time from a pinned revision of this file. Keep the three columns stable. Localize by target and link back here. Update the table and technical plan in the same PR when priorities change. Promote a target to Released only after tagging it.

> **Important:** Milestones and GitHub Issues are created **one release at a time** (not in bulk) so `dumb-factory` stays focused on a single active release.

---

## Completed Releases

- **`0.0.1`** — Initial sequential loop (`gh issue list` -> `claude -p` -> `WaitForMerge`).
- **`0.0.2`** — Parallel worker slots (`slots` / `--slots`), cross-platform per-process git worktrees under `os.UserCacheDir()`, open-PR claim tracking, host-side PR publishing (`parallel-worker-slots`, archived).
- **`0.0.3`** — Opt-in idle lifecycle automation: Feature auto-close (`auto_close_features`), dedicated offline OpenSpec archive PR (`auto_archive_openspec` + `archive_skill`), and post-merge Milestone auto-close (`auto_close_milestone`) (`milestone-lifecycle-automation`, archived).
- **`0.0.4`** — Nested structured `coder`/`reviewer` JSON config, multi-harness read-only PR reviewer adapters (`claude`, `antigravity`/`agy`, `codex`), and bounded Draft PR review/fix loop with `needs-human-review` escalation (`multi-harness-pr-review`, archived).
- **`0.0.5`** — Multi-harness coders, provider attribution, verified review heads, conflict recovery and clearer batch outcomes ([archived change](../openspec/changes/archive/2026-12-18-symmetric-coder-and-attribution/proposal.md)).

### `0.0.6` — Progress Streaming, Telemetry Store, Cost Dashboard & Provider Quota Pauses

Released at tag `release/0.0.6` (commit `14b8043`).

- **OpenSpec:** [Progress and cost dashboard](../openspec/changes/archive/2026-12-18-progress-and-cost-dashboard/proposal.md) and [provider quota pauses](../openspec/changes/archive/2026-12-18-harness-rate-limit-pause/proposal.md)
- **Scope:** One local factory per repository with a duplicate-launch status report. A single telemetry writer with per-run JSON summaries and JSONL events outside worktrees, live stages, tokens, USD costs and step durations. Blueprint, stage, worker and attempt identifiers for the built-in workflow. An embedded offline `dashboard.html` and an optional live page with `--ui <addr>`. Provider quota pauses across slots in continuous mode, and a failed `--once` run without waiting. Unique transcripts across repositories, and absent metrics distinct from measured zeros.

---

### `0.0.7` — Antigravity review and recovery

Released opt-in [Antigravity ACP review](../openspec/changes/archive/2026-12-22-antigravity-acp/proposal.md) and [ephemeral stdio MCP](../openspec/changes/archive/2026-12-22-ephemeral-stdio-mcp/proposal.md). Incomplete inspection keeps a PR in Draft. See the [native qualification results](agy-acp-native-review.md) and [review recovery procedure](operations.md#resume-an-interrupted-review).

The [review resume specification](../openspec/specs/pr-review-resume/spec.md) covers foreground restart and admission by a running factory. The [offline regression for #116](../openspec/changes/archive/2026-12-21-resume-pr-review/tasks.md) verified Ready readback after an interrupted response.

### `0.0.8` — Antigravity ACP coding

Released opt-in [Antigravity ACP coding](../openspec/changes/archive/2026-12-23-antigravity-acp-coder/proposal.md). The coder can continue in the same session through review fixes. Operators can select coder and reviewer transports independently. See [tool setup](tool-setup.md) and [recovery instructions](operations.md#resume-an-interrupted-review).

### `0.0.9` — Free slots after Ready

Released [slot release for Ready PRs](../openspec/changes/archive/2026-12-24-release-slots-for-ready-prs/proposal.md). With `max_open_issue_prs` set, a watcher monitors verified Ready PRs under that limit and repairs conflicts and failed CI. See [observed slot waits](ready-pr-slot-analysis.md).

### `0.0.10` — Factory Panel dashboard

Released the [Factory Panel dashboard](design/README.md) as a live page and an offline report:

- [Task cycles and execution telemetry](../openspec/changes/archive/2026-12-27-group-dashboard-attempts/proposal.md) count one outcome per cycle and every execution in usage.
- [Separate sections](../openspec/changes/archive/2026-12-27-dashboard-sections/proposal.md) cover current work, history and usage on wide and narrow screens in light and dark themes.
- [Provider limits](../openspec/changes/archive/2026-12-27-provider-limit-collection/proposal.md) show the five-hour and weekly windows of Claude and Codex, and of Antigravity when `provider_limits` lists it.
- The [headless coder timeout](tool-setup.md) is configurable with `coder_timeout`.
- The factory [backs off repeated milestone completion failures](../openspec/changes/archive/2026-12-27-milestone-retry-backoff/proposal.md).

### `0.0.11` — Graceful shutdown and local hub

Released [graceful shutdown](../openspec/changes/archive/2026-12-28-graceful-agent-shutdown/proposal.md). The first interrupt stops dispatch, retries and merge waits. Active agents in every slot finish within their usual time limits and deliver their results to GitHub. Finished code becomes a Draft PR that `dumb-factory resume` can continue. The log, both dashboards and the hub show which slots are still running. A second interrupt forces cancellation.

Released the [local hub](../openspec/changes/archive/2026-12-27-fleet-hub/proposal.md). `dumb-factory hub --ui <host:port>` shows every factory of one user on one machine and opens each repository dashboard through the same address.

### `0.0.12` — Embedded skills and workers

[Released on 30 December 2026](https://github.com/CroixANI/dumb-factory/releases/tag/release/0.0.12).

- [Built-in skills](../openspec/changes/archive/2026-12-30-repo-init-and-embedded-skills/proposal.md) let a repository use the factory without adding skill files. Maintainers can [override each skill](tool-setup.md#skill-resolution) and [choose a coder model and effort per issue](tool-setup.md#coder-settings-per-issue).
- [Repository commands](tool-setup.md#repository-commands) prepare issue worktrees. The host [runs the declared checks](operations.md#host-check-step) before publishing an issue PR or pushing a fix or conflict repair. Archive PRs skip these commands.
- [Hub statistics](statistics.md) compare delivery time, usage and reported costs across repositories.
- Maintainers can [request an archive PR](operations.md#archive-a-completed-feature) for a completed Feature without a milestone. They can also [compare archive plans](operations.md#archive-plan-comparison) with the changes the coder committed.

## Planned Release Order

All releases follow the [architecture principles](./architecture.md#architecture-principles-and-enforcement). Keep the Go binary and its embedded dashboard free of external dependencies. See [Open Factory Spec and dumb-factory](open-factory-spec.md) for the architecture and an example graph.

#### Documentation for harness changes

Track a documentation task in each integration's OpenSpec `tasks.md` and carry it into the release milestone. Before release, check it against the tested CLI versions: update [architecture](architecture.md) and its diagrams, reconcile [runtime plans](agent-runtime.md) with shipped behavior, and check the [README](../README.md), [tool setup](tool-setup.md), [repository setup](repo-setup.md) and [operations](operations.md) for affected instructions. Verify examples against the implementation and check links.

### 0.0.13 — Codex App Server and usage of sessions outside factories

Add Codex App Server as an opt-in transport for review first, then coding. Verify scoped MCP, turn cancellation, review isolation, tool events and cumulative usage. Keep headless Codex available. Compare App Server with Antigravity ACP before sharing session code.

- [ ] Document App Server startup, thread and turn lifetimes, scoped MCP, cancellation and usage counters. Include a tested configuration and rollback.

[Session usage](../openspec/changes/session-usage/proposal.md) adds a skill that you run in a Claude Code or Codex session, such as one that plans a release. It records the tokens and reported cost of the session. An orchestrator can also record the threads it started and label them with their pull request or release. The existing [statistics page](statistics.md) of the hub shows them apart from factory work, with a total for each label. This part does not depend on Codex App Server.

- [ ] Document the skill, its installation, the recorded data, the labels and its limits. Verify an example against the usage that the harness reports.

#### Diagnostics, testing and fixes

- [Record tool versions at startup](https://github.com/CroixANI/dumb-factory/issues/636) and [run the full test suite nightly on macOS and Windows](https://github.com/CroixANI/dumb-factory/issues/637).
- Reject a failed Codex turn even when its error exceeds the stream line limit.
- Preserve newer remote-tracking refs when GitHub returns an outdated PR head.

### 0.0.14 — Usage of Antigravity sessions

[Antigravity session usage](../openspec/changes/session-usage-antigravity/proposal.md) extends the recorded sessions of 0.0.13 to Antigravity. The maintainer first checks real session files. The implementation then needs a small read-only SQLite reader in Go.

- [ ] Document Antigravity sessions and their limits. Verify an example against the usage that the harness reports.

[Merge policy](../openspec/changes/factory-merge-policy/proposal.md), stage 1, adds an opt-in `report` mode. The factory assesses each Ready issue pull request as `low`, `medium` or `high` from changed paths, changed lines and the delivery, and posts the result on the pull request. It merges nothing. See [Merging low-risk pull requests](#merging-low-risk-pull-requests) for stage 2.

- [ ] Document the `merge_policy` block and `report` mode.

For factory work, [compare coding time per changed line](https://github.com/CroixANI/dumb-factory/issues/625) when task sizes are known. [Show the median number of changed lines per task and flag oversized tasks](https://github.com/CroixANI/dumb-factory/issues/627).

### 0.0.15 — Claude Code sessions and hooks

Verify trusted workspace behavior, temporary hooks and unattended result submission. Gate rollout on reliable session control without mandatory global setup.

- [ ] Document Claude session control, workspace trust, hook configuration and cleanup. Explain permission failures and the supported fallback.

### 0.0.16 — Persistent slot worktrees

[Reuse worktrees](../openspec/changes/persistent-slot-worktrees/proposal.md) under the repository lock with clean resets, explicit cache preservation and disposable fallback. Keep all attempt state separate.

### 0.0.17 — Agent observability

Build on [measurements collected since the first adapter](agent-runtime.md#measurements-from-the-first-adapter). Inspect stage, tool, skill and usage records across providers with explicit coverage and privacy boundaries.

- [ ] Document event sources, provider coverage, missing values, cost calculation and privacy. Verify a dashboard example against recorded usage.

### 0.1.0 — Declarative JSON blueprints

[Blueprints](../openspec/changes/declarative-blueprints/proposal.md) add opt-in bounded graphs of agents, host actions and human gates to the built-in workflow. Resolve workers per stage and validate typed results in Go. Preserve conflict checks, review budgets and human merge authority. See the [example](open-factory-spec.md#example).

- [ ] Render dynamic workflow graphs from declarative blueprints using recorded stage transitions.
- [ ] Document [stage-to-harness routing](../openspec/changes/declarative-blueprints/tasks.md), result validation and how to return to the built-in workflow.

### 0.1.x — Analytics, evaluations and experiments

First aggregate cost and delivery time by issue, feature and release. Separate AI approval from human and CI waits. Next evaluate agents on fixed historical fixtures with known outcomes. Finally compare skill revisions over equal observation windows.

#### Merging low-risk pull requests

[Merge policy](../openspec/changes/factory-merge-policy/proposal.md), stage 2, lets the factory merge pull requests that it assessed as `low`. Today it never merges. The change replaces the calibrated risk score that was planned here with a tier from deterministic rules, and it holds the requirements.

- Stage 1 ships in 0.0.14 and only reports. Run it for at least two weeks and compare the assessments with the maintainer's decisions.
- Review the stage 2 requirements with those figures before any stage 2 issue is created. Assign the release then. It can be earlier than 0.1.x.
- Before `merge` mode is enabled in this repository, the maintainer removes the required approval from the `protect-main` ruleset. A separate GitHub identity for the factory is later work. Never use an administrator bypass.
- Later work: a tier that a model can raise, review by several models, a separate count of slots that wait for a factory merge, and detection of reverts.

- [ ] Update the statements that the factory never merges in the [README](../README.md), [tool setup](tool-setup.md), [repository setup](repo-setup.md) and [runtime direction](agent-runtime.md) when stage 2 ships.

### Project Website and Documentation (after 0.1.0)

- Extend the separate landing site with public documentation. Keep its build independent of the CLI and dashboard.
- Use Markdown in `docs/` as the single source for user guides and reference pages. Publish only selected pages and keep internal reviews out of site navigation and search.
- Show a terminal demo, the dashboard and the path from an issue to a human-reviewed PR. Link the README to a walkthrough that takes a new user from repository setup to their first PR.
- Cover provider configuration, permissions, workers, skills, slots, costs and troubleshooting. Include runnable JSON Blueprint examples for common workflows.
- Update guides and examples in the same PR as behavior changes. Check the site build and links in CI.
- At public launch, configure GitHub Pages for the registered domain `dumbfactory.dev`. Verify DNS and HTTPS before sharing the site.

### `release/0.2.0` — Dashboard Update Notices and Manual Installation *(Idea 7)*
- **OpenSpec:** [openspec/changes/self-update-soaking/](../openspec/changes/self-update-soaking/proposal.md)
- **Scope:**
  - Show the running version, eligible version and GitHub release link in the static and live dashboards. Idle checks and `dumb-factory update --check` only report availability.
  - Keep `--version`, same-major release selection and optional stable release soaking (30 days by default, with hotfix detection).
  - Only an explicit `dumb-factory update` downloads and installs a binary after SHA-256 verification. Operators restart manually. No supervisor is required.

### `release/0.2.1` — Optional systemd User Service
- Provide a ready-to-use `dumb-factory.service` example for Linux operators who want unattended operation. Run as the repository owner with an explicit working directory, configuration path and access to the configured tools.
- Document opt-in startup at boot, operation after logout, restart on failure, log inspection and removal. Verify that a deliberate stop leaves the service stopped.
- Keep updates manual. Document how to stop the service, run `dumb-factory update` and start it again.
- Keep direct CLI startup available on Linux, macOS and Windows. The factory never installs, enables or invokes systemd itself.

### `release/0.2.7` — Cloud Publishing
- **OpenSpec:** [openspec/changes/cloud-publishing/](../openspec/changes/cloud-publishing/proposal.md)
- **Scope:**
  - Let the optional hub publish the overview and the repository dashboards over HTTPS to a site that the operator deploys. Publishing stays off unless configured.
  - Send data only from the hub to the site. The site cannot control a factory. Published pages leave out local paths, logs and free text written by agents.
  - Build the site as a separate project, `dumb-factory-cloud`.

Versions 0.2.2 to 0.2.6 are reserved for ideas that are not planned yet.

---

## Phase 5 backlog

R24, R25 and R27 are deferred. Review the evidence in each brief before proposing a change. R26 and R28 use the existing OpenSpec changes and release entries above.

| Item | Gate |
| --- | --- |
| [R24. Nonblocking archive reconciliation](phase-5-backlog.md#r24-nonblocking-archive-reconciliation) | Record archive waits that delay eligible work for a later release. Agree on idle and `--once` behavior. |
| [R25. Incremental telemetry aggregates](phase-5-backlog.md#r25-incremental-telemetry-aggregates) | Show degradation in benchmarks at representative run history sizes. |
| [R26. Persistent slot worktrees](../openspec/changes/persistent-slot-worktrees/proposal.md) | Verify exclusive slot ownership, clean reuse and cleanup under the repository lock. See the 0.0.16 entry. |
| [R27. Configurable issue selection](phase-5-backlog.md#r27-configurable-issue-selection) | Show a need for a second order and agree on concrete priority rules. |
| [R28. Declarative blueprints](../openspec/changes/declarative-blueprints/proposal.md) | Verify stable built-in workflows and step contracts. See the existing 0.1.0 entry. |

## Ideas for Future Releases

### OpenSpec archives for completed Features without a milestone

- Add opt-in discovery of eligible completed Features to the [manual archive workflow](operations.md#archive-a-completed-feature). Define maintainer authorization for public and internal repositories before enabling automatic dispatch.
- Keep Feature archival independent of release publication and leave the merge to the maintainer.

### Recovery after an interrupted run

- Continue Drafts left by a shutdown automatically after a restart.
- Record unfinished work after a crash or a forced stop and add commands to acknowledge or requeue it. See [Deferred work](../openspec/changes/archive/2026-12-28-graceful-agent-shutdown/design.md#deferred-work).

### Release progress on the statistics dashboard

- Show the release name, a progress bar and a summary such as **0.0.6 — 15 of 19 tasks complete (79%)**.
- Count each task in the milestone once, excluding parent features and pull requests. Break the total down by status — completed, awaiting merge, in review, in progress, blocked or ready to start.
- When enough data is available, show average task duration, token usage per task and an estimated release completion date.

### Final stage (unassigned) — Adversarial code review with two LLM harnesses and a judge

Explore this last, after the planned releases and the dashboard work above. Keep the existing single-reviewer workflow as the default. Start with high-risk changes to limit token use.

Proposed fragment for the operator's local `config.json` (design sketch only, currently unsupported). Set `enabled` to `true` to opt in. Each role selects its own provider, model and effort. The judge runs in a fresh session and may reuse a provider.

```json
{
  "adversarial_review": {
    "enabled": false,
    "scope": "high_risk",
    "reviewers": [
      { "provider": "claude", "model": "sonnet", "effort": "high" },
      { "provider": "antigravity", "model": "gemini-4-neon-high", "effort": "high" }
    ],
    "judge": { "provider": "claude", "model": "opus", "effort": "medium" },
    "max_cross_checks": 1
  }
}
```

1. For eligible PRs, run two distinct read-only harnesses independently against the same head SHA and acceptance criteria. Each finding needs a code location, a failure scenario and supporting evidence.
2. Let each reviewer challenge the other's findings within the configured limit. Skip this step if both reports are empty. Give the judge anonymized arguments and access to the same revision. Ask for a reasoned decision per finding, including defects reported by only one reviewer.
3. Publish one deduplicated report. Route confirmed blockers to the existing fix loop and unresolved material disagreements to human review. Keep the PR in Draft on incomplete or invalid results. Respect quota pauses and existing round limits. Discard stale verdicts after a push and review the new SHA. CI and manual merge remain mandatory.

Before expanding beyond high-risk PRs, compare this mode with single review on the same historical diffs with known defects and clean controls. Measure confirmed defects found, false positives, human escalations, latency and tokens per role. Swap report order in the evaluation to test judge consistency.

References include [Parallel Adversarial Review](https://github.com/prime-radiant-inc/parallel-adversarial-review) for cross-critique and [Judging the Judges](https://arxiv.org/abs/2406.07791) for position bias.
