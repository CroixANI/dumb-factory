# dumb-factory Roadmap

This document tracks the planned release order after **`release/0.0.5`**, linking each upcoming milestone to its OpenSpec change specification.

> **Important:** Milestones and GitHub Issues are created **one release at a time** (not in bulk) so `dumb-factory` stays focused on a single active release.

---

## Completed Releases

- **`0.0.1`** — Initial sequential loop (`gh issue list` -> `claude -p` -> `WaitForMerge`).
- **`0.0.2`** — Parallel worker slots (`slots` / `--slots`), cross-platform per-process git worktrees under `os.UserCacheDir()`, open-PR claim tracking, host-side PR publishing (`parallel-worker-slots`, archived).
- **`0.0.3`** — Opt-in idle lifecycle automation: Feature auto-close (`auto_close_features`), dedicated offline OpenSpec archive PR (`auto_archive_openspec` + `archive_skill`), and post-merge Milestone auto-close (`auto_close_milestone`) (`milestone-lifecycle-automation`, archived).
- **`0.0.4`** — Nested structured `coder`/`reviewer` JSON config, multi-harness read-only PR reviewer adapters (`claude`, `antigravity`/`agy`, `codex`), and bounded Draft PR review/fix loop with `needs-human-review` escalation (`multi-harness-pr-review`, archived).
- **`0.0.5`** — Multi-harness coders, provider attribution, verified review heads, conflict recovery and clearer batch outcomes ([archived change](../openspec/changes/archive/2026-12-18-symmetric-coder-and-attribution/proposal.md)).

---

## Planned Release Order

All releases follow the [design principles](../README.md#design-principles). Keep Go and frontend dependencies at zero.

### Provider quota pauses (proposed, release unassigned)
- [OpenSpec proposal](../openspec/changes/harness-rate-limit-pause/proposal.md) for shared, cancellable waits and automatic recovery on the configured provider.

### 1. `release/0.0.6` — Progress Streaming, Telemetry Store & Cost Dashboard *(Ideas 5 + 6)*
- **OpenSpec:** [openspec/changes/progress-and-cost-dashboard/](../openspec/changes/progress-and-cost-dashboard/proposal.md)
- **Scope:**
  - Enforce one local factory per repository. Parallel slots feed a single telemetry writer. A duplicate launch reports the last recorded slot status and warns if the heartbeat is stale.
  - Store per-run JSON summaries and JSONL events outside worktrees. Track live stages, streaming progress, tokens, USD costs and step durations across restarts.
  - Self-contained embedded HTML dashboard (`go:embed`) updated atomically as static `dashboard.html` on every transition and optionally served live via `--ui <addr>`.
  - Future dashboard enhancement after provider quota events are available — show a pause notification, affected provider, local reset time, countdown and recovery. Keep static snapshots timestamped.

### 2. `release/0.0.7` — Persistent Slot Worktrees for Large Repos *(Idea 9)*
- **OpenSpec:** [openspec/changes/persistent-slot-worktrees/](../openspec/changes/persistent-slot-worktrees/proposal.md)
- **Scope:**
  - `worktree_mode: "persistent" | "ephemeral"` (default `"persistent"`) under `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/slot-<S>/`.
  - Deterministic hard reset/clean between tasks with opt-in `worktree_keep_paths` to preserve heavy build/dependency caches (`node_modules`, `.venv`, etc.).
- Requires repository locking from `0.0.6`.

### 3. `release/0.0.8` — `dumb-factory init` & Embedded Skills *(Idea 4)*
- **OpenSpec:** [openspec/changes/repo-init-and-embedded-skills/](../openspec/changes/repo-init-and-embedded-skills/proposal.md)
- **Scope:**
  - `dumb-factory init [--force] [--skip-labels]` scaffolding templates, labels, and default skills in one command.
  - Embedded default skills (`go:embed`) with clean precedence (`config path` -> `repo default` -> `embedded default`).

### 4. `release/0.1.0` — Declarative Workflows & Per-Step Model/Effort *(Idea 8 — Research Needed)*
- **Status:** Intentionally left as a research brief (no OpenSpec change authored yet) until we inspect reference designs:
  - [`coleam00/archon`](https://github.com/coleam00/archon) — reusable declarative workflow blocks & step primitives.
  - [`CroixANI/dw`](https://github.com/CroixANI/dw) — decomposing workflows (e.g. `bug-fix.md`) into composable mini-skills orchestrated by workflow definitions.
- **Key decisions to grill before authoring OpenSpec:**
  - Evaluate JSON workflow definitions using Go’s standard `encoding/json` package.
  - Per-step `provider`, `model`, `effort`, prompt/mini-skill, and conditional transitions (e.g. cheap/fast model for lint fixes, high-effort model for architecture/review).
  - Optional CI/checks gate (`gh pr checks`) as a first-class workflow block before human review.

### 5. `release/0.2.0` — Self-Update with Release Soaking *(Idea 7)*
- **OpenSpec:** [openspec/changes/self-update-soaking/](../openspec/changes/self-update-soaking/proposal.md)
- **Scope:**
  - Build-time `Version` injection (`--version`), SemVer Major-version breaking-change guard, and `SHA256SUMS.txt` cryptographic verification.
  - Channels: `manual` (default), `latest`, and `stable` (`soak_days: 30` with hotfix-cycle detection) for unattended headless servers.
  - `dumb-factory update [--check]` subcommand and idle-only periodic checks.
