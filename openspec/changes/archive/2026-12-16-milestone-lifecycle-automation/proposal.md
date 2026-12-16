# Proposal

## Why

After `dumb-factory` finishes every atomic task in a Feature and Milestone, a human still has to manually close parent `type:feature` issues, sync and archive OpenSpec changes via a separate PR, wait for that PR to merge, and finally close the `release/X.Y.Z` Milestone to trigger the GitHub Actions release workflow. Automating this post-task lifecycle closes the full autonomous loop from issue queue to published release binaries while keeping destructive/release actions strictly opt-in and safe.

## What Changes

- Add three opt-in lifecycle flags plus an archive skill path to `config.json` (all defaulting to safe `false` values for backwards compatibility):
  - `auto_close_features` (`bool`, default `false`)
  - `auto_close_milestone` (`bool`, default `false`)
  - `auto_archive_openspec` (`bool`, default `false`)
  - `archive_skill` (`string`, default `.agents/skills/archive-milestone/SKILL.md`)
- Extend `internal/git.WorktreeManager` with named detached worktree lifecycle (`PrepareNamed`, `CleanupNamed`) so non-issue workflows such as Milestone OpenSpec archiving run inside the same per-process runtime directory with mutex-serialized git safety.
- Add GitHub Feature and Milestone lifecycle operations in `internal/github`:
  - Detect completed `type:feature` parent issues (combining Feature body checklists `- [ ] #N`/`- [x] #N`, `Part of #F` references in Milestone issues, and optional GraphQL `subIssues`), closing them with a summary comment only when at least one child task exists and all child tasks are `CLOSED`.
  - List open `release/*` Milestones, extract referenced OpenSpec change names (`openspec/changes/<name>`) from Milestone descriptions and Feature bodies, detect already-open archive PRs to prevent duplicates across restarts, and close completed Milestones.
- Add an offline-sandbox-compatible `.agents/skills/archive-milestone/SKILL.md` workflow skill instructing the coder to sync delta specs into `openspec/specs/`, move active changes into `openspec/changes/archive/YYYY-MM-DD-<name>/`, verify checks, and commit cleanly for host-side PR publishing.
- Wire an idle-time lifecycle pass in `main.go` (executing only when zero worker slots are active):
  - Close completed `type:feature` issues when `auto_close_features` is enabled.
  - For any open `release/*` Milestone with `closed_issues > 0 && open_issues == 0` when `auto_close_milestone` is enabled:
    - If `auto_archive_openspec` is enabled and active referenced OpenSpec change directories still exist on `origin/main`, reuse an existing open archive PR or run the offline coder with `archive_skill` in a named worktree, publish the archive PR from the host, and wait for it to merge.
    - Close the Milestone **only** after the archive PR merges (or immediately when no active OpenSpec changes remain / `auto_archive_openspec` is `false`). If the archive PR is closed without merging or fails, place the Milestone on cooldown and do **not** close it.

## Capabilities

### New Capabilities
- `feature-auto-close`: Automatic detection and closure of completed parent `type:feature` issues once all linked child tasks are closed (guarded against closing empty draft features).
- `milestone-auto-release`: Opt-in lifecycle automation for completed `release/*` Milestones, including OpenSpec change discovery, dedicated archive PR orchestration via `archive_skill`, duplicate archive PR protection, failure/unmerged cooldowns, and post-merge Milestone closure.

### Modified Capabilities
- `runtime-workspace`: Add named detached worktree management (`PrepareNamed`, `CleanupNamed`) inside the per-process runtime `worktrees/` directory for non-issue orchestrator tasks such as Milestone OpenSpec archiving.

## Impact

- `internal/config`: adds `AutoCloseFeatures`, `AutoCloseMilestone`, `AutoArchiveOpenSpec`, `ArchiveSkill`, `DefaultArchiveSkill`, and `EffectiveArchiveSkill()`.
- `internal/git`: adds `PrepareNamed`, `CleanupNamed`, and `NamedWorktreePath` on `WorktreeManager`.
- `internal/github`: adds `internal/github/lifecycle.go` (Milestone listing/closing, Feature child-task resolution and closure, OpenSpec change extraction, open archive PR detection) + unit tests.
- `.agents/skills/archive-milestone/SKILL.md`: new Agent Skills Specification compliant workflow skill for offline OpenSpec archiving.
- `main.go` / `lifecycle.go`: wires idle lifecycle reconciliation into `pool.run(ctx)` with per-milestone cooldowns and comprehensive unit tests.
- `docs/architecture.md`, `docs/tool-setup.md`, `docs/repo-setup.md`, `README.md`: document opt-in lifecycle flags, archive skill workflow, and updated Mermaid lifecycle diagrams.
