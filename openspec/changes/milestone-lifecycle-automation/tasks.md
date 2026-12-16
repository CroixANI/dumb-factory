# Tasks

## 1. Configuration & Named Worktrees

- [x] 1.1 Add opt-in lifecycle fields (`AutoCloseFeatures`, `AutoCloseMilestone`, `AutoArchiveOpenSpec`, `ArchiveSkill`), `DefaultArchiveSkill = ".agents/skills/archive-milestone/SKILL.md"`, and `EffectiveArchiveSkill()` to `internal/config/config.go` (preserving `false` defaults and backwards compatibility), update `docs/tool-setup.md` with the new config fields, and verify with unit tests in `internal/config/config_test.go` plus all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`).

- [x] 1.2 Add `NamedWorktreePath(name string)`, `PrepareNamed(ctx context.Context, name string)`, and `CleanupNamed(name string)` to `internal/git/worktree.go` (sanitizing names safely and delegating `Prepare`/`Cleanup` through them), and verify with temporary-git-repo unit tests in `internal/git/worktree_test.go` plus all `AGENTS.md` checks.

## 2. GitHub Lifecycle APIs & Archive Skill

- [x] 2.1 Create `internal/github/lifecycle.go` and `internal/github/lifecycle_test.go` implementing: `MilestoneInfo` and `ListOpenReleaseMilestones(owner, repo)` (`release/*` filter), `CloseMilestone(owner, repo, number)`, `ListIssuesByMilestone(owner, repo, milestoneTitle)` (open + closed), `ExtractFeatureChildTasks` (combining checklist `- [ ] #N`/`- [x] #N`, `Part of #F`, and optional GraphQL `subIssues`), `CloseIssueWithComment(owner, repo, number, comment)`, `ExtractOpenSpecChanges(texts ...string)` (excluding `archive`), and `FindOpenArchivePR(owner, repo, milestoneNumber)` (matching `spec/archive-milestone-<M>`), and verify with comprehensive unit tests plus all `AGENTS.md` checks.

- [x] 2.2 Create `.agents/skills/archive-milestone/SKILL.md` (with Agent Skills Specification YAML frontmatter) instructing the offline sandboxed coder to branch locally from `origin/main` on `spec/archive-milestone-<M>`, sync delta specs cleanly into `openspec/specs/`, move active changes into `openspec/changes/archive/YYYY-MM-DD-<name>/`, run `AGENTS.md` checks, commit cleanly, and return structured JSON for host PR publishing; update `docs/repo-setup.md` to document `archive-milestone/SKILL.md`, and verify YAML frontmatter validity plus all `AGENTS.md` checks.

## 3. Idle Lifecycle Integration & Architecture Docs

- [x] 3.1 Wire opt-in idle lifecycle reconciliation in `main.go` and a new `lifecycle.go` (depends on 1.1, 1.2, 2.1): add `onIdle` hook to `pool.run(ctx)` running only when zero slots are active; close completed `type:feature` issues (`>= 1` child task, all `CLOSED`) when `auto_close_features` is true; for open `release/*` Milestones with `closed_issues > 0 && open_issues == 0` when `auto_close_milestone` is true, check active OpenSpec changes on `origin/main`, reuse an existing open archive PR or run offline `archive_skill` in named worktree `archive-milestone-<M>` + `runner.PublishPR` + `runner.WaitForMerge` when `auto_archive_openspec` is true, close the Milestone only on `PRMerged` (or when no active changes remain), apply per-milestone cooldown on failure or `PRClosed`, and verify with unit tests in `lifecycle_test.go` plus all `AGENTS.md` checks and cross-platform builds.

- [ ] 3.2 Update `docs/architecture.md` and `README.md` (depends on 3.1) to document the opt-in Feature auto-close, OpenSpec archive PR workflow, Milestone auto-close lifecycle, and updated Mermaid system/sequence diagrams, and verify all `AGENTS.md` checks pass.

## Workflow follow-up

- Once `milestone-lifecycle-automation` tasks are merged, test the new automated archive & Milestone close loop (or archive via OpenSpec) and release `release/0.0.3`.
