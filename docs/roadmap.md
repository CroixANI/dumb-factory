# dumb-factory Roadmap

This document tracks the release history and planned release order after **`release/0.0.6`**, linking milestones to their OpenSpec change specifications.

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
- **Scope:**
  - Enforce one local factory per repository. Parallel slots feed a single telemetry writer. A duplicate launch reports the last recorded slot status and warns if the heartbeat is stale.
  - Store per-run JSON summaries and JSONL events outside worktrees. Track live stages, streaming progress, tokens, USD costs and step durations across restarts.
  - Record blueprint, stage, worker and attempt identifiers for the built-in workflow before introducing configurable graphs.
  - Self-contained embedded HTML dashboard (`go:embed`) updated atomically as static `dashboard.html` on every transition and optionally served live via `--ui <addr>`.
  - In continuous mode, pause calls to an exhausted provider across slots. Retain worktrees and review rounds, keep monitoring other PRs and resume on the configured provider. Under `--once`, report failure without waiting for a reset.
  - Show provider pauses, local reset times when known, next attempts and recovery. The live dashboard counts down to the next attempt. Offline snapshots show the observation time.
  - Keep transcripts unique across repositories, bound stream processing memory and distinguish absent metrics from measured zeros. Verify the final `--once` summary after cleanup and build all five release targets in PR CI.

---

## Planned Release Order

All releases follow the [architecture principles](./architecture.md#architecture-principles-and-enforcement). Keep the Go binary and its embedded dashboard free of external dependencies. See [Open Factory Spec and dumb-factory](open-factory-spec.md) for the architecture and an example graph.

### 1. `release/0.0.7` — Persistent Slot Worktrees for Large Repos *(Idea 9)*
- **OpenSpec:** [openspec/changes/persistent-slot-worktrees/](../openspec/changes/persistent-slot-worktrees/proposal.md)
- **Scope:**
  - `worktree_mode: "persistent" | "ephemeral"` (default `"persistent"`) under `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/slot-<S>/`.
  - Deterministic hard reset/clean between tasks with opt-in `worktree_keep_paths` to preserve heavy build/dependency caches (`node_modules`, `.venv`, etc.).
- Requires repository locking from `0.0.6`.

#### Worker settings for this repository’s 0.0.7 release run

Before starting the factory or marking the first tasks `agent:ready`, verify the following settings for the full release.

- [ ] Use Antigravity (`agy`) as coder with model `gemini-4-neon-high` and effort `high`.
- [ ] Use Claude (`claude`) as reviewer with model `sonnet`, effort `medium` and `max_rounds: 3`.
- [ ] Check that any explicit binary paths match the new roles and confirm the effective settings in the startup log before dispatch.

After the release, compare tokens by provider per completed task, task duration, review rounds and manual interventions against available 0.0.6 data. Record missing measurements as unavailable.

### 2. `release/0.0.8` — Embedded Skills & Workers

- [OpenSpec change](../openspec/changes/repo-init-and-embedded-skills/proposal.md)
- Start with built-in Markdown procedures. No `init` command, automatic templates, label provisioning or mandatory OpenSpec files.
- Prefer explicit paths, then `.dumb-factory/skills/`, legacy agent skills and finally embedded defaults.
- Bind worker roles to configured harnesses. Preserve optional review and archive behavior.

### 3. `release/0.1.0` — Declarative JSON Blueprints

- [OpenSpec change](../openspec/changes/declarative-blueprints/proposal.md) and [example workflow](open-factory-spec.md#example)
- Keep the existing workflow by default. Allow an operator to select a bounded graph of agent stages, host actions and human gates.
- Resolve worker settings per stage. Validate typed results and route in Go. Preserve conflict checks, review budgets and human merge authority.
- Further references for reusable steps include [Archon](https://github.com/coleam00/archon) and [dw](https://github.com/CroixANI/dw). Consider CI gates, nested graphs, scorers and benchmarks separately.

### 4. Project Website and Documentation (after 0.1.0)

- Build an English landing page and documentation site with Astro and Starlight in `website/`. Keep the site build independent of the CLI and dashboard.
- Use Markdown in `docs/` as the single source for user guides and reference pages. Publish only selected pages and keep internal reviews out of site navigation and search.
- Show a terminal demo, the dashboard and the path from an issue to a human-reviewed PR. Link the README to a walkthrough that takes a new user from repository setup to their first PR.
- Cover provider configuration, permissions, workers, skills, slots, costs and troubleshooting. Include runnable JSON Blueprint examples for common workflows.
- Update guides and examples in the same PR as behavior changes. Check the site build and links in CI.
- At public launch, configure GitHub Pages for the registered domain `dumbfactory.dev`. Verify DNS and HTTPS before sharing the site.

### 5. `release/0.2.0` — Self-Update with Release Soaking *(Idea 7)*
- **OpenSpec:** [openspec/changes/self-update-soaking/](../openspec/changes/self-update-soaking/proposal.md)
- **Scope:**
  - Build-time `Version` injection (`--version`), SemVer Major-version breaking-change guard, and `SHA256SUMS.txt` cryptographic verification.
  - Channels: `manual` (default), `latest`, and `stable` (`soak_days: 30` with hotfix-cycle detection) for unattended headless servers.
  - `dumb-factory update [--check]` subcommand and idle-only periodic checks.

---

## Completed Work Without a Release Assignment

### Explicit PR review resume

The `resume --pr <number>` command can request a slot from the running factory or continue one interrupted review in the foreground. The [PR review resume specification](../openspec/specs/pr-review-resume/spec.md) describes the supported behavior. Task 4.1 verified the legacy #116 recovery and foreground restart offline, including Ready readback after an interrupted response. It also verified CGO-disabled builds for Linux and macOS on amd64 and arm64 and for Windows on amd64. See the [archived OpenSpec tasks](../openspec/changes/archive/2026-12-21-resume-pr-review/tasks.md).

## Phase 5 backlog

R24, R25 and R27 are deferred. Review the evidence in each brief before proposing a change. R26 and R28 use the existing OpenSpec changes and release entries above.

| Item | Gate |
| --- | --- |
| [R24. Nonblocking archive reconciliation](phase-5-backlog.md#r24-nonblocking-archive-reconciliation) | Record archive waits that delay eligible work for a later release. Agree on idle and `--once` behavior. |
| [R25. Incremental telemetry aggregates](phase-5-backlog.md#r25-incremental-telemetry-aggregates) | Show degradation in benchmarks at representative run history sizes. |
| [R26. Persistent slot worktrees](../openspec/changes/persistent-slot-worktrees/proposal.md) | Verify exclusive slot ownership, clean reuse and cleanup under the repository lock. See the existing 0.0.7 entry. |
| [R27. Configurable issue selection](phase-5-backlog.md#r27-configurable-issue-selection) | Show a need for a second order and agree on concrete priority rules. |
| [R28. Declarative blueprints](../openspec/changes/declarative-blueprints/proposal.md) | Verify stable built-in workflows and step contracts. See the existing 0.1.0 entry. |

## Ideas for Future Releases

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
