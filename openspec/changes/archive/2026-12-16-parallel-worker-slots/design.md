# Design

## Context

`dumb-factory` currently runs a sequential single-issue loop in `main.go`, executing `SubprocessCoder` directly in the repository root (`git rev-parse --show-toplevel`) and selecting a single issue via `github.NextWorkableIssue`. See `proposal.md` for motivation and `specs/` for behavioral requirements.

Key repository constraints:
- Go standard library only (zero external dependencies in `go.mod`).
- Cross-platform builds for Linux (`amd64`/`arm64`), macOS (`amd64`/`arm64`), and Windows (`amd64`).
- `golangci-lint` v2.16.0 (`revive`, `errorlint`, `misspell`, `unconvert`, `gofmt`).

## Goals / Non-Goals

**Goals:**
- Support 1..N concurrent coder slots with full filesystem and git branch isolation across both slots and separate `dumb-factory` processes.
- Keep `config.json` backwards-compatible (`slots` optional, defaulting to `1`, no new directory path fields).
- Prevent duplicate work across concurrent slots and process restarts without mutating GitHub issue labels.
- Keep `main.go` and `internal/*` testable with pure unit tests and real temporary-git-repo integration tests.

**Non-Goals:**
- Automated reviewer agent loops (v2 separate change).
- Filtering by a specific GitHub Milestone or tracking multiple Milestones simultaneously (future change).
- Implementing the `progress/` telemetry format (reserved as a sibling directory inside the runtime root for a future change).
- Reusing or keeping failed worktrees on disk.

## Decisions

### 1. Per-process runtime directory under `os.UserCacheDir()`
- **Decision:** Create a new package `internal/git` with a `RuntimeDir` / `WorktreeManager` rooted at:
  ```text
  <os.UserCacheDir()>/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/
    worktrees/
      issue-<N>/
  ```
  (Falling back to `os.TempDir()` only if `os.UserCacheDir()` fails.)
- **Rationale:** `os.UserCacheDir()` resolves natively across Linux (`~/.cache`), macOS (`~/Library/Caches`), and Windows (`%LocalAppData%`) on persistent disk (avoiding Linux `tmpfs` RAM limits in `/tmp`) with zero OS-specific build tags and zero `.gitignore` changes in target repositories. Including `<owner>-<repo>` plus `<timestamp>-pid-<PID>` isolates multiple concurrent processes across the same or different repositories and avoids PID-reuse collisions. Structuring `worktrees/` as a subdirectory leaves clean room for future sibling directories like `progress/`.
- **Alternatives considered:**
  - `.worktrees/` inside the repo: requires `.gitignore` edits in every target repo and risks confusing `Glob`/`Grep`/linters.
  - `os.TempDir()` (`/tmp`): often RAM-backed `tmpfs` on Linux and aggressively cleaned on macOS/Windows.
  - Configurable `worktree_dir` in `config.json`: unnecessary config surface area per user decision.

### 2. Detached `git worktree` per issue + mutex-serialized git metadata mutations
- **Decision:** `WorktreeManager.Prepare(ctx, issueNumber)` fetches `origin main` (falling back to local `HEAD` if `origin/main` is absent) and runs `git worktree add --detach <worktreePath> <baseRef>`. A `sync.Mutex` inside `WorktreeManager` serializes `git fetch` / `git worktree add` / `git worktree remove` / `git worktree prune` calls against the shared `.git` directory so concurrent workers never race on `.git/index.lock` or `.git/worktrees`.
- **Rationale:** Git rejects checking out the same branch (`main`) in two worktrees simultaneously. Using `--detach` at `origin/main` avoids branch conflicts and allows the coder to run `git checkout -b feat/issue-<N>-<slug>` cleanly inside its isolated worktree. Serializing only the fast git metadata commands (not the coder run itself) eliminates `.git` lock contention.
- **Cleanup:** `WorktreeManager.Cleanup(issueNumber)` runs `git worktree remove --force <path>` followed by `os.RemoveAll(path)` fallback and `git worktree prune`. Called via `defer` in each worker regardless of outcome (merged, closed, failed, timeout, canceled). At startup, `WorktreeManager.Prune()` clears stale references from crashed prior runs. At shutdown, `RuntimeDir.Cleanup()` removes the process's `<timestamp>-pid-<PID>` folder.

### 3. Open-PR claim detection instead of GitHub labels
- **Decision:** Add `github.OpenPRClaimedIssues(owner, repo string) (map[int]string, error)` backed by `gh pr list --repo <owner>/<repo> --state open --limit 100 --json number,url,body,headRefName,closingIssuesReferences`. An issue `#N` is considered claimed if `#N` appears in `closingIssuesReferences`, matches `(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s+#(\d+)` in the PR body, or matches `(?i)(?:^|[^a-z0-9])issue-(\d+)(?:[^0-9]|$)` in `headRefName`.
- **Rationale:** Requires zero label mutations on GitHub and cannot leave stale `agent:in-progress` labels behind after `kill -9` or power loss. Combining `closingIssuesReferences` (GitHub's native Development link) with body/branch fallbacks makes detection reliable even before/without GraphQL linkage.
- **Alternative considered:** Adding/removing an `agent:in-progress` label on issues — rejected because crashes leave orphaned labels requiring manual cleanup.

### 4. Bounded worker pool with coordinator-owned scheduling in `main.go`
- **Decision:** Keep scheduling single-threaded in the coordinator loop while running workers in goroutines bounded by `slots`:
  - Maintain `active map[int]bool` and `cooldowns map[int]time.Time` protected by a mutex (or owned exclusively by the coordinator communicating via a `doneCh chan workerDone` channel).
  - Using a coordinator loop + `doneCh`:
    1. While `len(active) < slots` (and under `--once`, `dispatched < slots`):
       - Fetch eligible issues via `github.NextWorkableIssues(owner, repo, opts, needed)` passing `Exclude: union(active, activeCooldowns)` (or fetch once per poll tick and dispatch up to `freeSlots` issues in one poll!).
       - Fetching once per poll tick and returning up to `freeSlots` unblocked issues avoids redundant `gh issue list` + `gh pr list` calls when multiple slots are free!
    2. For each dispatched issue, allocate a free slot ID (`1..slots`), mark `active[issue.Number] = true`, and launch `go runWorker(...)`.
    3. When a worker finishes (merged, closed, failed, or canceled), it sends `workerDone{slotID, issueNum, failed}` on `doneCh` after its deferred worktree cleanup finishes.
    4. In `--once` mode: dispatch up to `slots` issues on the first poll, wait for all dispatched workers (`len(active) == 0`), and return.
    5. On `ctx.Done()`: stop dispatching new issues, wait for all active workers (`wg.Wait()`), clean up the process runtime directory, and exit.
- **Rationale:** Coordinator-owned state eliminates lock complexity, performs only 1 GitHub poll per tick regardless of `slots`, naturally enforces `--once` batch semantics, and guarantees every worktree is cleaned up before the process exits.

### 5. `SubprocessCoder` stderr control & Milestone prompt enrichment
- **Decision:** Add `SuppressStderr bool` (default `false`) to `runner.SubprocessCoder`. When `slots == 1`, `SuppressStderr` is `false` (live `os.Stderr` + captured in run log file, preserving current behavior). When `slots > 1`, `SuppressStderr` is `true` (stderr captured solely to the per-run transcript file in `log_dir`).
- Extend `github.Issue` with `Milestone *Milestone` (`struct { Title string }`) fetched via `gh issue list --json number,title,body,state,labels,milestone`, and append `**Milestone:** <title>` in `buildPrompt` when non-empty.
- Update `.agents/skills/implement-issue/SKILL.md` to document detached worktree branching (never `git checkout main`) and passing `--milestone "<title>"` + `Closes #<N>` to `gh pr create`.

## Risks / Trade-offs

- **Merge conflicts between parallel PRs** → Bounded by keeping slots occupied until PR merge/close (small `slots` like 2–3 limits drift) and relying on `Blocked by #NNN` for tasks touching the same files.
- **GitHub API rate limits with parallel `WaitForMerge` pollers** → Each occupied slot polls `gh pr view` every `poll_interval` (default 30s = 2 req/min per slot), which stays well within GitHub's 5,000 req/hour limit for typical slot counts (2–5).
- **Hard process crash (`SIGKILL`) leaves worktree folders on disk** → Next startup runs `git worktree prune`; timestamped `<timestamp>-pid-<PID>` directories never collide with new runs and can be safely deleted manually from the cache dir.
- **Tests invoking real `git` binary** → `internal/git` tests use `t.TempDir()` bare remote + clone so tests are fast, deterministic, offline, and cross-platform.
