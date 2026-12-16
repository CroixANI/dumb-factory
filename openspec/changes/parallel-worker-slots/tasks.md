# Tasks

## 1. Configuration, Coder Stderr Control & Runtime Workspace

- [ ] 1.1 Add optional `Slots int` (`json:"slots,omitempty"`) and `EffectiveSlots() int` (default `1`) to `internal/config/config.go` (plus interactive prompt in `RunSetup`), add `SuppressStderr bool` to `runner.SubprocessCoder` in `internal/runner/coder.go` (capturing stderr only to the run log file when true while still teeing to `os.Stderr` when false), update `docs/tool-setup.md` for `slots` and `--slots`, and verify with unit tests in `internal/config/config_test.go` and `internal/runner/coder_test.go` plus all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`).
- [ ] 1.2 Create package `internal/git` (`internal/git/worktree.go`) implementing a cross-platform per-process runtime root under `os.UserCacheDir()/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/` (falling back to `os.TempDir()` only if `os.UserCacheDir()` fails) with `worktrees/` subdirectory and `0700` permissions, mutex-serialized `Prune()`, `Prepare(ctx, issueNumber)` (`git fetch origin main` + `git worktree add --detach` at `origin/main` with local `HEAD` fallback), `Cleanup(issueNumber)` (`git worktree remove --force` + fallback `os.RemoveAll` + `git worktree prune`), and `Close()` (removing the process run directory), and verify with real temporary-repo unit tests in `internal/git/worktree_test.go` plus all `AGENTS.md` checks.

## 2. Issue Claim Tracking & Workflow Skill

- [ ] 2.1 Extend `github.Issue` in `internal/github/issues.go` with `Milestone` metadata (`milestone` JSON field), add `OpenPRClaimedIssues(owner, repo string)` (`gh pr list --state open --json number,url,body,headRefName,closingIssuesReferences`) detecting claimed issues via `closingIssuesReferences`, `Closes/Fixes/Resolves #N` body text, and `issue-<N>` branch names, and add `NextWorkableIssues(owner, repo string, opts FilterOptions, limit int)` supporting `Exclude map[int]bool` (keeping `NextWorkableIssue` compatible), and verify with unit tests in `internal/github/issues_test.go` plus all `AGENTS.md` checks.
- [ ] 2.2 Update `.agents/skills/implement-issue/SKILL.md` (and `docs/repo-setup.md`) so the coder branches directly from `origin/main` without running `git checkout main` (safe inside detached git worktrees) and links both Development (`Closes #<N>` in PR body) and Milestone (`--milestone "<title>"` when the issue specifies a Milestone) on `gh pr create`, and verify YAML frontmatter validity plus all `AGENTS.md` checks.

## 3. Worker Pool Integration

- [ ] 3.1 Wire the bounded parallel worker pool in `main.go` (depends on 1.1, 1.2, 2.1): add `--slots` CLI flag override (validating `>= 1`), initialize `internal/git` runtime workspace with startup `Prune()` and deferred `Close()`, dispatch up to `slots` unblocked unclaimed issues concurrently via `NextWorkableIssues` + `OpenPRClaimedIssues` (skipping active and cooled-down issues), keep each slot occupied through `WaitForMerge` with deferred worktree cleanup on all outcomes, apply per-issue cooldown (`poll_interval`) on failure without disrupting other slots, propagate `**Milestone:** <title>` in `buildPrompt`, attach `slot` and `issue` fields to per-slot loggers and set `SuppressStderr = effectiveSlots > 1`, implement `--once` single-batch semantics and graceful `SIGINT`/`SIGTERM` cancellation with `wg.Wait()`, update `docs/architecture.md` and `README.md`, and verify with unit tests in `main_test.go` plus all `AGENTS.md` checks and cross-platform builds.

## Workflow follow-up

- After all tasks are merged into `main`, sync specs and archive `parallel-worker-slots` via OpenSpec (`openspec-archive-change`), then close Milestone `release/0.0.2` to trigger the automated release workflow.
