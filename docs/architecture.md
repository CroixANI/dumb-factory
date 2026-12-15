# Architecture

`dumb-factory` is a minimal, Go standard-library-only terminal orchestrator that turns a curated GitHub issue queue into pull requests using a headless coding agent.

It intentionally stays thin: it does **not** clone repositories, manage GitHub credentials, run an LLM SDK, or merge pull requests. Instead, it coordinates existing local CLIs (`git`, `gh`, and a headless coder binary such as `claude`) around a well-structured repository.

---

## System Overview

```mermaid
flowchart LR
    subgraph Local["Local Environment"]
        CFG["~/.config/dumb-factory/config.json"]
        DF["dumb-factory (Go binary)"]
        LOGS["log_dir/*.log (per-run transcripts)"]
        REPO["Local Git Repo (AGENTS.md, .agents/skills, openspec/)"]
        CODER["Headless LLM Harness (e.g. claude -p)"]
        GHCLI["gh CLI + git"]
    end

    subgraph GitHub["GitHub Repository"]
        MS["Milestones (release/X.Y.Z)"]
        ISS["Issues (type:feature, type:task, Blocked by)"]
        PR["Pull Requests + CI"]
        REL["GitHub Actions Release Workflow"]
    end

    CFG --> DF
    DF -->|"list issues, check blockedBy, poll PR"| GHCLI
    GHCLI <-->|"REST / GraphQL"| ISS
    GHCLI <-->|"PR state"| PR
    DF -->|"read workflow_skill"| REPO
    DF -->|"prompt on stdin + JSON schema"| CODER
    CODER <-->|"edit files, run checks, branch/push/PR"| REPO
    CODER -->|"create PR (Closes #N)"| PR
    CODER -->|"structured JSON + stderr"| DF
    DF -->|"save stdout/stderr"| LOGS
    PR -->|"human review & merge"| ISS
    ISS -->|"all closed -> close milestone"| MS
    MS -->|"milestone closed trigger"| REL
```

---

## Execution Lifecycle

Each iteration of the main loop processes at most one unblocked issue from discovery through PR completion:

```mermaid
sequenceDiagram
    participant DF as dumb-factory
    participant GH as GitHub (via gh CLI)
    participant FS as Local Repo
    participant Agent as Headless Coder (claude -p)
    participant Human as Reviewer / CI

    DF->>GH: gh issue list (open issues + labels)
    GH-->>DF: Issues sorted ascending by #
    DF->>DF: Skip type:feature & missing issue_label
    DF->>GH: GraphQL Issue.blockedBy + scan body "Blocked by #NNN"
    GH-->>DF: Open blockers (if any)

    alt No workable issue
        DF->>DF: Sleep poll_interval (or exit if --once)
    else Workable issue #N found
        DF->>FS: Read workflow_skill (.agents/skills/implement-issue/SKILL.md)
        DF->>Agent: Spawn headless subprocess (prompt on stdin, --output-format json, --json-schema)
        Note over DF,Agent: Heartbeat logged every 30s; 30m timeout enforced
        Agent->>FS: Read AGENTS.md, OpenSpec Reference, code & tests
        Agent->>FS: Create branch, implement, run gofmt/golangci-lint/vet/test/build
        Agent->>GH: Push branch & open PR (Closes #N)
        Agent-->>DF: JSON envelope with structured_output {status, prUrl, branch, summary}
        DF->>FS: Save full stdout/stderr transcript to log_dir

        alt status == "success" and prUrl present
            loop Every poll_interval until MERGED or CLOSED
                DF->>GH: gh pr view <prUrl> --json state,mergedAt
                GH-->>DF: OPEN / MERGED / CLOSED
            end
            Human-->>GH: Review & merge PR (auto-closes #N)
        else Failed or no PR
            DF->>DF: Log error/summary & backoff sleep poll_interval
        end
    end
```

---

## Package Structure & Responsibilities

| Path | Responsibility |
|---|---|
| `main.go` | CLI flags (`--config`, `--debug`, `--once`), `log/slog` setup, `SIGINT`/`SIGTERM` context cancellation, prompt assembly (`workflow_skill` + issue), and main orchestration loop. |
| `internal/config` | Loading, saving (`0600`), defaults (`PollInterval`, `LogDir`), and interactive first-run setup for `~/.config/dumb-factory/config.json`. |
| `internal/github` | Listing open issues via `gh`, filtering (`type:feature` always skipped, optional `RequiredLabel`), and blocker detection combining GraphQL native `blockedBy` with body-text `Blocked by #NNN` (logical OR). |
| `internal/runner/coder.go` | `Coder` interface, `SubprocessCoder` execution with timeout and heartbeats, Claude JSON envelope unwrapping (`structured_output`, `result`, cost/turn metadata), and saving per-run transcript logs. |
| `internal/runner/pr_watcher.go` | Context-aware polling of PR state (`gh pr view`) returning `PRMerged`, `PRClosed`, or `PRCanceled`. |

---

## What `dumb-factory` Requires

### From the Local Environment

- **Pre-cloned target repository:** `dumb-factory` must be launched inside a local git clone (`git rev-parse --show-toplevel` determines the working directory passed to the coder).
- **Authenticated CLIs on `PATH`:**
  - `git` configured with push access to `origin`.
  - `gh` authenticated with a token that can read/write **Issues**, **Pull requests**, and **Contents**.
  - A **headless LLM coding harness** (e.g. `claude`) already authenticated and capable of non-interactive execution.
- **Verification toolchain:** whatever tools the repository's `AGENTS.md` / `workflow_skill` require (for this repo: Go, `gofmt`, `golangci-lint v2.16.0`).
- **Writable config and log paths:** `~/.config/dumb-factory/config.json` and `log_dir` (default `~/.local/state/dumb-factory/logs`).

### From GitHub & the Target Repository

- **Issue hierarchy:** Milestones (`release/X.Y.Z`) -> parent Feature issues (`type:feature`, automatically skipped) -> atomic Task/Bug issues (`type:task`, `type:bug`).
- **Explicit readiness gate (recommended):** setting `issue_label: "agent:ready"` prevents `dumb-factory` from picking draft issues before they are reviewed.
- **Dependencies:** expressed via GitHub's native **Blocked by** sidebar relationship and/or `Blocked by #NNN` lines in the issue body.
- **Explicit workflow skill file:** a markdown skill file at `workflow_skill` (e.g. `.agents/skills/implement-issue/SKILL.md`, formatted per the [Agent Skills Specification](https://agentskills.io/specification)) describing repo rules, verification checks, PR conventions (`Closes #NNN`), and the required JSON output contract.
- **Specifications (optional, recommended):** OpenSpec (`openspec/config.yaml`, `openspec/specs/`, `openspec/changes/`) referenced from Milestone descriptions and the `OpenSpec Reference` field in Feature/Task issues.

---

## Constraints & Current Limitations

- **Headless LLM harnesses only:** `SubprocessCoder` invokes the coder in non-interactive batch mode (`-p --output-format json --json-schema ... --permission-mode acceptEdits --allowedTools ...`) with the prompt piped via `stdin`. Harnesses that require an interactive TTY, browser prompts, or manual tool approvals will hang or fail.
- **CLI flag coupling:** `SubprocessCoder` currently passes Claude Code CLI flags (`-p`, `--output-format json`, `--json-schema`, `--permission-mode`, `--allowedTools`, `--max-turns`). Supporting another headless harness (e.g. Codex CLI or an API-backed runner) requires adapting the flags or implementing the `runner.Coder` interface.
- **Single sequential worker:** only one issue runs at a time directly in the repository's working directory. Concurrent runs against the same checkout would collide on git branches and files.
- **Human-in-the-loop review and merge:** `dumb-factory` never merges PRs, enables auto-merge, or runs an automated reviewer loop. It waits in `WaitForMerge` until a human (or external merge flow) merges or closes the PR.
- **One repository per process:** each process targets one `repo` from its config file; running multiple repositories requires separate processes with `--config <path>`.
- **Operational bounds:** `gh issue list` fetches up to 100 open issues per poll; each coder run is capped at `CoderTimeout` (30 minutes).
- **Zero external Go dependencies:** the codebase strictly uses the Go standard library (`go.mod` has no `require` dependencies) and must cross-compile for Linux, macOS, and Windows.

---

## Planned Extension Points (v2)

Markers (`// --- v2: ...`) in the source highlight three planned evolutions:

1. **Parallel workers with git worktrees** (`main.go`, `internal/runner/coder.go`): add `Config.Slots` and run a worker pool where each slot gets an isolated `git worktree` cleaned up after PR merge.
2. **Automated reviewer role** (`internal/runner/pr_watcher.go`): after a PR opens, run a reviewer agent cycle until all review comments are addressed before signaling merge-ready.
3. **Pluggable `Coder` implementations** (`internal/runner/coder.go`): swap `SubprocessCoder` for other headless harnesses or direct API runners via the `Coder` interface without changing the main loop.
