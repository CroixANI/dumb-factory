# Architecture

`dumb-factory` is a minimal, Go standard-library-only terminal orchestrator that turns a curated GitHub issue queue into pull requests using a headless coding agent.

It intentionally stays thin: it does **not** clone repositories, manage GitHub credentials, run an LLM SDK, or merge pull requests. Instead, it coordinates existing local CLIs (`git`, `gh`, and a headless coder binary such as `claude`) around a well-structured repository.

A bounded pool of worker **slots** (`slots` in config, `--slots` on the command line, default `1`) processes several unblocked issues concurrently. Each active issue runs in its own detached `git worktree` inside a per-process runtime directory, so slots never share a working tree and never touch the repository's primary checkout.

---

## System Overview

```mermaid
flowchart LR
    subgraph Local["Local Environment"]
        CFG["~/.config/dumb-factory/config.json"]
        subgraph DF["dumb-factory (Go binary)"]
            COORD["Coordinator (poll, claims, cooldowns)"]
            POOL["Worker pool: slot 1..N"]
            LIFE["Idle lifecycle reconciler (opt-in)"]
        end
        subgraph RT["Runtime dir (os.UserCacheDir)"]
            WT["worktrees/issue-N (detached at origin/main)"]
            AWT["worktrees/archive-milestone-M (detached at origin/main)"]
        end
        LOGS["log_dir/*.log (per-run transcripts)"]
        REPO["Local Git Repo (AGENTS.md, .agents/skills, openspec/)"]
        CODER["Headless LLM Harness (e.g. claude -p), one per slot"]
        GHCLI["gh CLI + git"]
    end

    subgraph GitHub["GitHub Repository"]
        MS["Milestones (release/X.Y.Z)"]
        ISS["Issues (type:feature, type:task, Blocked by)"]
        PR["Pull Requests + CI"]
        REL["GitHub Actions Release Workflow"]
    end

    CFG --> COORD
    COORD -->|"list issues, blockedBy, open-PR claims"| GHCLI
    COORD -->|"dispatch up to free slots"| POOL
    POOL -->|"git fetch origin main + worktree add --detach"| WT
    REPO -->|"shared .git"| WT
    POOL -->|"read workflow_skill"| REPO
    POOL -->|"prompt on stdin (+ Milestone) + JSON schema"| CODER
    CODER <-->|"branch, edit, run checks, commit"| WT
    CODER -->|"structured JSON (+ stderr)"| POOL
    POOL -->|"save stdout/stderr"| LOGS
    POOL -->|"git push + gh pr create --milestone (Closes #N); poll PR"| GHCLI
    GHCLI <-->|"REST / GraphQL"| ISS
    GHCLI <-->|"PR state"| PR
    PR -->|"human review & merge"| ISS
    COORD -.->|"all slots idle, nothing workable"| LIFE
    LIFE -.->|"close Feature when all child tasks CLOSED"| ISS
    LIFE -.->|"git ls-tree origin/main openspec/changes/name"| REPO
    LIFE -.->|"PrepareNamed + archive_skill coder"| AWT
    REPO -.->|"shared .git"| AWT
    LIFE -.->|"publish spec/archive-milestone-M PR, wait for merge"| PR
    LIFE -.->|"close completed release/* Milestone"| MS
    MS -->|"milestone closed trigger"| REL
```

Dotted edges are only active when the opt-in lifecycle flags are enabled (see [Feature & Milestone Lifecycle Automation](#feature--milestone-lifecycle-automation)); with the defaults a human closes Features and Milestones manually.

---

## Execution Lifecycle

The coordinator loop owns all scheduling state (active issues, slot occupancy, cooldowns). On each poll tick it fills free slots; each worker keeps its slot occupied from worktree creation until its PR is merged or closed:

```mermaid
sequenceDiagram
    participant DF as Coordinator
    participant W as Worker (slot K)
    participant GH as GitHub (via gh CLI)
    participant WT as Worktree (runtime dir)
    participant Agent as Headless Coder (claude -p)
    participant Human as Reviewer / CI

    DF->>WT: Create runtime dir, git worktree prune (startup)

    loop Every poll_interval while free slots exist
        DF->>GH: gh pr list --state open (claims via closingIssuesReferences, Closes #N, issue-N branch)
        GH-->>DF: Claimed issue numbers
        DF->>GH: gh issue list (open issues + labels + milestone)
        GH-->>DF: Issues sorted ascending by #
        DF->>DF: Skip type:feature, missing issue_label, active, cooled-down, PR-claimed
        DF->>GH: GraphQL Issue.blockedBy + scan body "Blocked by #NNN"
        GH-->>DF: Up to free-slot count of unblocked issues

        alt No workable issue
            opt All slots idle and a lifecycle flag is enabled
                DF->>DF: Idle lifecycle reconciliation (see Feature & Milestone Lifecycle Automation)
            end
            DF->>DF: Re-poll at once if a Feature/Milestone was closed, else wait poll_interval (or exit if --once and nothing active)
        else Workable issue #N found
            DF->>W: Dispatch #N to a free slot (goroutine)
            W->>WT: git fetch origin main + git worktree add --detach worktrees/issue-N origin/main
            W->>Agent: Spawn in worktree (prompt = workflow_skill + issue + **Milestone:** title)
            Note over W,Agent: Heartbeat every 30s; 30m timeout; stderr only to log file when slots > 1
            Agent->>WT: Read AGENTS.md, OpenSpec, code; branch from origin/main; implement; run checks; commit
            Agent-->>W: JSON {status, prUrl, branch, prTitle, prBody, summary}
            W->>W: Save stdout/stderr transcript to log_dir

            alt status == "success"
                W->>GH: git push + gh pr create --milestone <title> (body has Closes #N), unless prUrl given
                loop Every poll_interval until MERGED or CLOSED
                    W->>GH: gh pr view <prUrl> --json state,mergedAt
                    GH-->>W: OPEN / MERGED / CLOSED
                end
                Human-->>GH: Review & merge PR (auto-closes #N)
            else Failed, timeout, or no PR
                W->>W: Log error/summary
            end
            W->>WT: git worktree remove --force issue-N + prune (always)
            W-->>DF: workerDone (failure puts #N on cooldown for poll_interval)
        end
    end

    Note over DF: SIGINT/SIGTERM or --once batch done: stop dispatching, wait for workers (under --once, run one idle lifecycle pass), remove runtime dir
```

---

## Feature & Milestone Lifecycle Automation

After every Task in a Feature and Milestone is merged, `dumb-factory` can optionally finish the remaining lifecycle steps: close completed parent Features, archive the Milestone's OpenSpec changes through a dedicated PR, and close the `release/X.Y.Z` Milestone, which triggers the GitHub Actions release workflow. Everything is **opt-in** and **off by default**.

### Configuration

| `config.json` field | Type | Default | Effect |
|---|---|---|---|
| `auto_close_features` | `bool` | `false` | Close open `type:feature` issues whose child tasks are all `CLOSED`. |
| `auto_close_milestone` | `bool` | `false` | Close open `release/*` Milestones with `closed_issues > 0` and `open_issues == 0`. |
| `auto_archive_openspec` | `bool` | `false` | Only with `auto_close_milestone`: archive still-active OpenSpec changes via a PR before closing the Milestone. |
| `archive_skill` | `string` | `.agents/skills/archive-milestone/SKILL.md` | Skill file (relative to the repository root) used as the archive coder prompt. |

The reconciler (`lifecycle.go`) is wired into the coordinator only when `auto_close_features` or `auto_close_milestone` is `true`.

### Idle Lifecycle Reconciliation

```mermaid
sequenceDiagram
    participant DF as Coordinator (onIdle)
    participant GH as GitHub (via gh CLI)
    participant Git as Local git (origin/main)
    participant WT as worktrees/archive-milestone-M
    participant Agent as Headless Coder (archive_skill)
    participant Human as Reviewer

    Note over DF: Runs only when 0 slots are active and no workable issue was found

    opt auto_close_features
        DF->>GH: List all issues (open + closed)
        loop Each open type:feature issue F
            DF->>GH: GraphQL subIssues of F (best-effort)
            DF->>DF: Children = body checklist "- [ ] #N" + "Part of #F" + subIssues
            alt No child tasks
                DF->>DF: Skip (empty-feature guard)
            else Any child OPEN
                DF->>DF: Log open children, keep F open
            else All children CLOSED
                DF->>GH: Comment child list + close F
            end
        end
    end

    opt auto_close_milestone
        DF->>GH: List open release/* Milestones
        loop Each Milestone M with closed_issues > 0 and open_issues == 0, not on cooldown
            opt auto_archive_openspec
                DF->>GH: List M issues; read M description + Feature bodies
                DF->>DF: Extract openspec/changes/NAME references
                DF->>Git: git fetch origin main + git ls-tree origin/main openspec/changes/NAME
                alt Active changes remain
                    DF->>GH: Find open PR on head spec/archive-milestone-M
                    alt Open archive PR exists
                        DF->>DF: Reuse it (no duplicate coder run)
                    else No open archive PR
                        DF->>WT: PrepareNamed("archive-milestone-M") at origin/main
                        DF->>Agent: archive_skill + Milestone + change list
                        Agent->>WT: Branch spec/archive-milestone-M, sync specs, move changes to archive/, run checks, commit
                        Agent-->>DF: JSON {status, branch, prTitle, prBody, summary}
                        DF->>GH: git push + gh pr create --milestone M
                        DF->>WT: CleanupNamed (always)
                    end
                    loop Every poll_interval until MERGED or CLOSED
                        DF->>GH: gh pr view (archive PR)
                    end
                    Human-->>GH: Review & merge archive PR
                    alt PR CLOSED unmerged, coder/publish failed
                        DF->>DF: Leave M open, cooldown poll_interval
                    end
                end
            end
            DF->>GH: Close Milestone M (only after archive PR MERGED or no active changes)
            GH-->>GH: release.yml publishes release/X.Y.Z binaries
        end
    end

    Note over DF: If a Feature or Milestone was closed, re-poll immediately, otherwise wait poll_interval
```

### Safety Guards

- **Idle-only:** the reconciler runs inside the coordinator goroutine only when zero slots are active and the poll found no workable issue (and once more before exiting under `--once`). It never races with running workers or a partially merged batch.
- **Empty-feature guard:** a Feature is closed only when at least one child task is found (checklist `- [ ] #N` / `- [x] #N`, `Part of #F` in other issues, or native sub-issues) and every child is `CLOSED`. Draft Features without children are skipped and logged.
- **Eligible Milestones only:** titles must start with `release/`, and the Milestone must have `closed_issues > 0` and `open_issues == 0`, so new empty Milestones are never closed.
- **Active-change check on `origin/main`:** OpenSpec change names are taken from the Milestone description and its Feature bodies (`openspec/changes/<name>`, excluding `archive`). Changes already archived manually are absent from `origin/main`, so the Milestone closes directly without an archive PR.
- **Duplicate archive PR reuse:** archive PRs always use branch `spec/archive-milestone-<M>` and worktree `archive-milestone-<M>`. After a restart an existing open PR on that branch is reused, so no second coder run or PR is created.
- **Close only after merge:** the Milestone is closed only when the archive PR is `MERGED`. If the coder fails, publishing fails, the coder uses another branch, or the PR is closed unmerged, the Milestone stays open and is placed on cooldown for `poll_interval`.
- **Human review stays mandatory:** archive PRs are never merged automatically; the archive PR is created without `Closes #N` and attached to the Milestone.
- **Offline archive coder:** like issue coders, the archive coder makes no network calls; `git fetch`, `git push`, and `gh pr create` run on the host.

---

## Runtime Directory & Worktrees

Every `dumb-factory` process creates its own runtime directory under the OS user cache directory (`os.UserCacheDir()`), falling back to `os.TempDir()` only if the cache directory cannot be resolved. No path setting is needed in `config.json`, and nothing is written inside the target repository's working tree.

```text
<os.UserCacheDir()>/dumb-factory/
  <owner>-<repo>/
    <YYYYMMDD-HHMMSS>-pid-<PID>/     # one per process (0700)
      worktrees/
        issue-<N>/                   # detached worktree per active issue
        archive-milestone-<M>/       # named worktree for an OpenSpec archive run (opt-in)
      progress/                      # reserved for a future change (not created yet)
```

| OS | `os.UserCacheDir()` | Example runtime root |
|---|---|---|
| Linux | `$XDG_CACHE_HOME` or `~/.cache` | `~/.cache/dumb-factory/acme-widgets/20261216-101500-pid-4242/` |
| macOS | `~/Library/Caches` | `~/Library/Caches/dumb-factory/acme-widgets/20261216-101500-pid-4242/` |
| Windows | `%LocalAppData%` | `%LocalAppData%\dumb-factory\acme-widgets\20261216-101500-pid-4242\` |

- **Isolation between processes:** the `<owner>-<repo>` segment separates repositories, and the `<timestamp>-pid-<PID>` segment separates concurrent (or restarted) processes for the same repository, even after PID reuse. A process only ever creates and removes its own run directory.
- **Isolation between slots:** each active issue gets `worktrees/issue-<N>`, created with `git worktree add --detach` at the freshly fetched `origin/main` (local `HEAD` if `origin/main` does not exist). Because the worktree is detached, the coder branches with `git checkout -b feat/issue-<N>-<slug> origin/main` and never needs to check out `main`, which the primary checkout may already hold.
- **Named worktrees:** non-issue workflows use `PrepareNamed`/`CleanupNamed` with a sanitized single-segment name (e.g. `archive-milestone-<M>`); `Prepare`/`Cleanup` for issues delegate to them with `issue-<N>`.
- **Shared `.git` safety:** `git fetch`, `git worktree add`, `git worktree remove`, and `git worktree prune` are serialized by a mutex in `internal/git`, so parallel slots do not race on `.git` lock files. Coder runs themselves are not serialized.
- **Cleanup:** a worker always removes its worktree (`git worktree remove --force`, then `os.RemoveAll` and `git worktree prune` as fallbacks) whether the PR was merged or closed, or the run failed, timed out, or was canceled. Transcript logs in `log_dir` are kept. On exit the process removes its own run directory.
- **Crash recovery:** at startup `dumb-factory` runs `git worktree prune` to drop stale worktree metadata left by crashed processes. Run directories from a hard kill (`SIGKILL`, power loss) never collide with new runs and can be deleted manually from the cache directory.

---

## Parallel Slots & Claim Tracking

- **Slot count:** `slots` in `config.json` (default `1`), overridden per run by `--slots <n>` (must be `>= 1`). With `slots > 1`, coder stderr goes only to the per-run transcript in `log_dir` to avoid interleaved terminal output, and every log line carries `slot` and `issue` fields.
- **One poll per tick:** the coordinator fetches claims and issues once per tick and dispatches up to the number of free slots, regardless of slot count.
- **No duplicate work:** an issue is skipped if it is already active in this process, on failure cooldown (`poll_interval`), or claimed by an open PR. A PR claims issue `#N` when GitHub lists it in `closingIssuesReferences`, its body contains `Closes/Fixes/Resolves #N`, or its head branch contains `issue-<N>`. Claims come from GitHub, so they survive restarts and also cover other `dumb-factory` processes; no labels are added or removed.
- **Milestone propagation:** the issue's Milestone title is added to the prompt as `**Milestone:** <title>` and passed to `gh pr create --milestone` when the host opens the PR, together with `Closes #N` for the Development link.
- **`--once`:** dispatches a single batch of up to `slots` issues, waits for all of them to finish (PR merged/closed or failure), then exits.
- **Shutdown:** on `SIGINT`/`SIGTERM` the coordinator stops dispatching, cancels running workers, waits for them (`wg.Wait()`) so each worktree is cleaned up, then removes the runtime directory.

---

## Package Structure & Responsibilities

| Path | Responsibility |
|---|---|
| `main.go` | CLI flags (`--config`, `--debug`, `--once`, `--slots`), `log/slog` setup, `SIGINT`/`SIGTERM` context cancellation, runtime directory setup, prompt assembly (`workflow_skill` + issue + Milestone), and the coordinator loop with the bounded worker pool and its `onIdle` hook. |
| `lifecycle.go` | Opt-in idle lifecycle reconciliation: Feature auto-close, active OpenSpec change detection on `origin/main`, archive coder run in a named worktree, archive PR reuse/publish/wait, Milestone close, and per-Milestone cooldowns. |
| `internal/config` | Loading, saving (`0600`), defaults (`PollInterval`, `LogDir`, `Slots`, `EffectiveArchiveSkill()`), opt-in lifecycle flags, and interactive first-run setup for `~/.config/dumb-factory/config.json`. |
| `internal/git` | Per-process runtime directory under `os.UserCacheDir()`, detached worktree `Prepare`/`Cleanup` and `PrepareNamed`/`CleanupNamed`, mutex-serialized git metadata commands, startup `Prune`, and `Close` (removing the run directory). |
| `internal/github` | Listing open issues (with Milestone) via `gh`, filtering (`type:feature` always skipped, optional `RequiredLabel`, `Exclude` set), multi-issue selection (`NextWorkableIssues`), blocker detection combining GraphQL native `blockedBy` with body-text `Blocked by #NNN` (logical OR), and open-PR claim detection (`OpenPRClaimedIssues`). |
| `internal/github/lifecycle.go` | `release/*` Milestone listing and closing, Milestone issue listing, Feature child-task extraction (checklist, `Part of #F`, sub-issues) and closing with a comment, OpenSpec change extraction, and open archive PR lookup (`spec/archive-milestone-<M>`). |
| `internal/runner/coder.go` | `Coder` interface, `SubprocessCoder` execution with timeout, heartbeats, and optional stderr suppression, Claude JSON envelope unwrapping (`structured_output`, `result`, cost/turn metadata), and saving per-run transcript logs. |
| `internal/runner/publish.go` | Host-side `git push` and `gh pr create` after a sandboxed coder commits locally, ensuring `Closes #N` and `--milestone`. |
| `internal/runner/pr_watcher.go` | Context-aware polling of PR state (`gh pr view`) returning `PRMerged`, `PRClosed`, or `PRCanceled`. |

---

## What `dumb-factory` Requires

### From the Local Environment

- **Pre-cloned target repository:** `dumb-factory` must be launched inside a local git clone (`git rev-parse --show-toplevel` determines the repository whose `.git` is shared by the worktrees). The primary checkout is not modified.
- **Authenticated CLIs on `PATH`:**
  - `git` (with `git worktree` support) configured with push access to `origin`.
  - `gh` authenticated with a token that can read/write **Issues**, **Pull requests**, and **Contents**.
  - A **headless LLM coding harness** (e.g. `claude`) already authenticated and capable of non-interactive execution.
- **Verification toolchain:** whatever tools the repository's `AGENTS.md` / `workflow_skill` require (for this repo: Go, `gofmt`, `golangci-lint v2.16.0`).
- **Writable paths:** `~/.config/dumb-factory/config.json`, `log_dir` (default `~/.local/state/dumb-factory/logs`), and the user cache directory for the runtime directory.

### From GitHub & the Target Repository

- **Issue hierarchy:** Milestones (`release/X.Y.Z`) -> parent Feature issues (`type:feature`, never picked as work) -> atomic Task/Bug issues (`type:task`, `type:bug`). For Feature auto-close, link children via a Feature body checklist (`- [ ] #N`), `Part of #F` in the child body, or native sub-issues.
- **Archive skill (only with `auto_archive_openspec`):** `archive_skill` (default `.agents/skills/archive-milestone/SKILL.md`) in the primary checkout, and Milestone descriptions or Feature bodies that reference `openspec/changes/<name>`.
- **Explicit readiness gate (recommended):** setting `issue_label: "agent:ready"` prevents `dumb-factory` from picking draft issues before they are reviewed.
- **Dependencies:** expressed via GitHub's native **Blocked by** sidebar relationship and/or `Blocked by #NNN` lines in the issue body. With several slots, use them for tasks that touch the same files to avoid conflicting PRs.
- **Explicit workflow skill file:** a markdown skill file at `workflow_skill` (e.g. `.agents/skills/implement-issue/SKILL.md`, formatted per the [Agent Skills Specification](https://agentskills.io/specification)) describing repo rules, verification checks, branching from `origin/main` (never `git checkout main` inside a worktree), PR conventions (`Closes #NNN`, Milestone), and the required JSON output contract.
- **Specifications (optional, recommended):** OpenSpec (`openspec/config.yaml`, `openspec/specs/`, `openspec/changes/`) referenced from Milestone descriptions and the `OpenSpec Reference` field in Feature/Task issues.

---

## Constraints & Current Limitations

- **Headless LLM harnesses only:** `SubprocessCoder` invokes the coder in non-interactive batch mode (`-p --output-format json --json-schema ... --permission-mode acceptEdits --allowedTools ...`) with the prompt piped via `stdin`. Harnesses that require an interactive TTY, browser prompts, or manual tool approvals will hang or fail.
- **CLI flag coupling:** `SubprocessCoder` currently passes Claude Code CLI flags (`-p`, `--output-format json`, `--json-schema`, `--permission-mode`, `--allowedTools`, `--max-turns`). Supporting another headless harness (e.g. Codex CLI or an API-backed runner) requires adapting the flags or implementing the `runner.Coder` interface.
- **Slots stay busy until merge:** a slot is held from worktree creation until its PR is merged or closed, so throughput is bounded by review speed. Parallel PRs branch from the same `origin/main` and can conflict; keep `slots` small (2–3) and use `Blocked by` for overlapping tasks.
- **Human-in-the-loop review and merge:** `dumb-factory` never merges PRs, enables auto-merge, or runs an automated reviewer loop. Each worker waits in `WaitForMerge` until a human (or external merge flow) merges or closes the PR.
- **Archive PR wait blocks dispatch:** the lifecycle reconciler runs in the coordinator goroutine, so while it waits for an archive PR to merge no new issues are dispatched. This is normally harmless because an eligible Milestone has no open issues left.
- **One repository per process:** each process targets one `repo` from its config file; running multiple repositories requires separate processes with `--config <path>`. Their runtime directories are isolated automatically.
- **Operational bounds:** `gh issue list` and `gh pr list` fetch up to 100 open items per poll; each coder run is capped at `CoderTimeout` (30 minutes); each occupied slot polls `gh pr view` every `poll_interval`.
- **Hard kills leave files behind:** after `SIGKILL` or power loss the run directory stays in the cache directory until removed manually (stale worktree metadata is pruned on the next start).
- **Zero external Go dependencies:** the codebase strictly uses the Go standard library (`go.mod` has no `require` dependencies) and must cross-compile for Linux, macOS, and Windows.

---

## Planned Extension Points (v2)

Planned evolutions not yet implemented:

1. **Automated reviewer role** (`internal/runner/pr_watcher.go`, marker `// --- v2: Reviewer role ---`): after a PR opens, run a reviewer agent cycle until all review comments are addressed before signaling merge-ready.
2. **Pluggable `Coder` implementations** (`internal/runner/coder.go`): swap `SubprocessCoder` for other headless harnesses or direct API runners via the `Coder` interface without changing the coordinator or workers.
3. **Progress telemetry** (`<runtime dir>/progress/`): a sibling of `worktrees/` reserved for per-slot progress files in a future change.
