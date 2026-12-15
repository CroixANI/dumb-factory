# dumb-factory

A minimal, Go standard-library-only terminal orchestrator that picks the next unblocked GitHub issue, runs a headless coding agent (e.g. `claude -p`), waits for the resulting PR to merge, and repeats.

## How it works

1. Loads `~/.config/dumb-factory/config.json` (or runs interactive setup on first run).
2. Fetches open issues via `gh`, skips `type:feature` parent issues (and any issue missing optional `issue_label`), and picks the lowest-numbered issue not blocked via GitHub `blockedBy` or `Blocked by #NNN` body text.
3. Reads the configured `workflow_skill` file (e.g. `.agents/skills/implement-issue/SKILL.md`), appends the issue details, and pipes the prompt to the headless coder on `stdin`.
4. Parses the structured JSON output (`{ status, prUrl, branch, summary }`), saves the full stdout/stderr transcript to `log_dir`, and polls the PR until it merges or closes.

## Quick Start

```sh
go build -o dumb-factory .
./dumb-factory --once --debug   # run a single issue with verbose logs
./dumb-factory                  # continuous loop
```

Flags: `--config <path>`, `--debug`, `--once`.

## Documentation

- [Architecture](docs/architecture.md) — system diagrams, execution lifecycle, environment/GitHub requirements, headless constraints, and v2 extension points.
- [Tool Setup & Configuration](docs/tool-setup.md) — prerequisites, PAT permissions, `config.json` reference, CLI flags, logs, and troubleshooting.
- [Repository Setup](docs/repo-setup.md) — preparing a target repo (`.agents/skills/`, OpenSpec, Issue/PR templates, labels, and `Blocked by` conventions).
- [AGENTS.md](AGENTS.md) — repository rules and mandatory pre-PR checks.

## Project Structure

```text
dumb-factory/
  main.go                      # CLI flags, logging, signal handling, main loop
  internal/
    config/                    # Config load/save, defaults, interactive setup
    github/                    # Issue listing, label filtering, blockedBy detection
    runner/                    # Headless coder subprocess, JSON parsing, PR watcher
  .agents/skills/              # Workflow skill (implement-issue) and OpenSpec skills
  docs/                        # Architecture, tool setup, and repo setup guides
  openspec/                    # OpenSpec configuration, specs, and changes
```

## Releases

Cross-platform binaries (Linux, macOS, Windows) and `SHA256SUMS.txt` are published automatically by [.github/workflows/release.yml](.github/workflows/release.yml) when closing a `release/X.Y.Z` Milestone (with `0` open issues) or pushing a `release/X.Y.Z` tag.
