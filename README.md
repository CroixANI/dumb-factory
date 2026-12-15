# dumb-factory

A terminal agent that picks the next unblocked GitHub issue, hands it to a coder (e.g. `claude`), waits for the PR to merge, then repeats.

## How it works

1. Loads `~/.config/dumb-factory/config.json` (or runs interactive setup on first run).
2. Lists open issues via `gh issue list`, skips parent `type:feature` issues (and any issue missing optional `issue_label`), and picks the lowest-numbered issue not blocked by another open issue.
3. Explicitly reads the workflow skill file configured by `workflow_skill` (e.g. `.agents/skills/implement-issue/SKILL.md`) and combines it with the GitHub issue details — no harness auto-discovery is required.
4. Runs the configured coder binary in non-interactive mode (e.g. `claude -p --output-format json --json-schema ...`) with the prompt on `stdin`, parses the structured JSON result (`{ status, prUrl, branch, summary }`), and saves the full transcript to `log_dir`.
5. Polls the created PR via `gh pr view` until it is merged or closed, then moves to the next issue.

## File structure

```
dumb-factory/
  main.go                        # entry point: wiring, signal handling, main loop
  go.mod
  README.md
  internal/
    config/
      config.go                  # Config struct, load, save, interactive setup
    github/
      issues.go                  # issue listing, blocked-by detection (GraphQL + body fallback)
    runner/
      coder.go                   # running the coder process, parsing JSON response
      pr_watcher.go              # polling a PR until merged/closed
```

All packages under `internal/` are unexported to other modules but cleanly separated internally.

## How to run

```sh
cd dumb-factory
go build -o dumb-factory .
./dumb-factory              # continuous loop
./dumb-factory --once --debug  # process one issue with verbose logs
```

Flags:
- `--config <path>` — override config path (default `~/.config/dumb-factory/config.json`)
- `--debug` — enable verbose `DEBUG` structured logs
- `--once` — process at most one workable issue and exit

On first run it asks for settings interactively and writes `~/.config/dumb-factory/config.json`.

## Config fields

| Field | Description |
|---|---|
| `repo` | GitHub repo in `owner/repo` form |
| `coder` | Binary to run (e.g. `claude`) |
| `workflow_skill` | Path inside the repo to the skill/prompt file (e.g. `.agents/skills/implement-issue/SKILL.md`) |
| `poll_interval` | Seconds between polls (default 30) |
| `issue_label` | Optional label filter (e.g. `agent:ready`); `type:feature` parent issues are always skipped |
| `log_dir` | Optional directory for per-run coder transcripts (default `~/.local/state/dumb-factory/logs`) |

## Documentation

- [Tool Setup & Configuration Guide](docs/tool-setup.md) — installing, configuring `~/.config/dumb-factory/config.json`, CLI flags, logs, and troubleshooting.
- [Repository Setup Guide](docs/repo-setup.md) — configuring a target GitHub repository (`.agents/skills/` + harness symlinks, OpenSpec, Issue/PR templates, labels, and `Blocked by`).

## Requirements

- `gh` CLI, authenticated (PAT needs `Issues: Read and write` and `Pull requests: Read and write`)
- `git` on PATH
- Coder binary (e.g. `claude`) on PATH

## "Blocked by" detection

Checks both GitHub GraphQL native `blockedBy` relationships and body-text `Blocked by #NNN` lines (logical OR). Parent issues labeled `type:feature` are automatically skipped so the factory only picks actionable tasks/bugs.

## Releases

GitHub Releases with cross-platform binaries are built automatically by `.github/workflows/release.yml` in two ways:
- **Closing a Milestone** whose title starts with `release/X.Y.Z` (e.g. `release/0.0.2` or `release/0.0.2 — Description`) with `0` open issues. After checks and cross-platform builds pass on `main`, the workflow creates and pushes the `release/X.Y.Z` tag and publishes the GitHub Release (skipping safely if the tag already exists).
- **Pushing a `release/X.Y.Z` tag** manually.

## Extension points (v2)

Comments in the source mark two planned parallel-execution and reviewer-role features:

- **Parallel workers** (`main.go`, `internal/runner/coder.go`): replace the sequential loop with a worker pool; one git worktree per slot.
- **Reviewer role** (`internal/runner/pr_watcher.go`): after a PR opens, run a reviewer agent in a cycle until all review requests are addressed.
- **Coder interface** (`internal/runner/coder.go`): `SubprocessCoder` satisfies `Coder`; swap in an API-based implementation without touching `main.go`.

---

## Handoff

> Copy this section as a prompt to continue development on another machine.

---

You are picking up a Go project called **dumb-factory** — a terminal application that acts as a minimal software factory. Here is everything you need to know.

### What it does

1. Reads config from `~/.config/dumb-factory/config.json` (created interactively on first run).
2. Calls `gh issue list` to find all open issues in the configured repo.
3. Picks the lowest-numbered issue that is not blocked by another open issue.
4. Builds a prompt by reading a skill file from inside the repo (path from config) and appending the issue title + body.
5. Spawns the configured coder binary (e.g. `claude -p`) with the prompt on stdin, expecting a JSON response with `{ status, prUrl, branch, summary }`.
6. If status=success and a PR URL is returned, polls the PR until it merges (using `gh pr view`).
7. Loops back to step 2.

The app does **not** clone repos, authenticate with GitHub, or manage git itself. It assumes `gh`, `git`, and the coder binary are already on PATH and authenticated.

### File structure

```
dumb-factory/
  main.go                          # entry point: signal handling, config load, main loop
  go.mod                           # module: dumb-factory, go 1.21, no external deps
  README.md
  internal/
    config/
      config.go                    # Config struct, loadOrCreate, saveConfig, interactive setup
    github/
      issues.go                    # nextWorkableIssue, isBlocked (GraphQL + body-text fallback)
    runner/
      coder.go                     # Coder interface, SubprocessCoder, CoderResult, CoderTimeout
      pr_watcher.go                # WaitForMerge, prState
```

### Config fields

```json
{
  "repo": "owner/repo",
  "coder": "claude",
  "workflow_skill": ".kiro/skills/implement-issue/SKILL.md",
  "poll_interval": 30
}
```

### Key design decisions

- **No external Go dependencies** — stdlib only (`os/exec`, `encoding/json`, `net/http` not even needed).
- **`Coder` is an interface** in `internal/runner/coder.go`. The concrete implementation is `SubprocessCoder`. This is the main extension point.
- **Blocked-by detection** uses GitHub GraphQL (`trackedInIssues`) first, then falls back to scanning the issue body for `Blocked by #NNN` text. GitHub's native "Blocked by" sidebar field (from GitHub Projects) is not exposed in the standard Issues API — body-text is the reliable fallback until GitHub adds it.
- **Config lives at** `~/.config/dumb-factory/config.json`, created on first run via interactive prompts.
- **Coder timeout** is 30 minutes (`CoderTimeout` constant in `runner/coder.go`), enforced via `exec.CommandContext`.
- **Repo root** is determined by `git rev-parse --show-toplevel` from the working directory at startup.

### What is NOT yet implemented (v2)

The source contains `// --- v2: ...` comment blocks marking these extension points:

1. **Parallel workers** (`main.go`): run multiple issues simultaneously using a worker pool. Each worker gets its own git worktree (`git worktree add`) so they don't conflict. `Config.Slots` (not yet in config) will control the pool size.

2. **Reviewer role** (`internal/runner/pr_watcher.go`): after a PR is opened, run a reviewer agent (e.g. `agy -p`) in a loop — it posts review comments via `gh`, the coder addresses them, repeat until no open review requests remain, then the PR is merge-ready. A new `internal/runner/reviewer.go` will implement this. Config will gain `reviewer` and `reviewer_skill` fields.

3. **GitHub "Blocked by" via API**: when GitHub exposes the native sidebar relationship via GraphQL, replace the body-text fallback in `internal/github/issues.go` with a proper API query.

### Suggested next steps

- `go build -o dumb-factory .` and smoke-test against a real repo with a couple of issues.
- Implement git worktree management: a `PrepareWorktree(repoRoot, branch string) (string, error)` function in a new `internal/git/worktree.go`, and a `CleanupWorktree` to remove it after the PR merges.
- Add `Slots int` to `Config` and implement the worker pool in `main.go` using a goroutine per slot and a channel to feed issues.
- Add `Reviewer string` and `ReviewerSkill string` to `Config`; implement `internal/runner/reviewer.go` with the review-cycle loop.
- Add a `--config` flag to `main.go` to override the default config path (useful for running multiple factory instances against different repos).
