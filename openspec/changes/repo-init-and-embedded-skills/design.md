# Design

## Context

Onboarding a new repo to `dumb-factory` currently involves following `docs/repo-setup.md` manually. Bundling default skills and templates via `go:embed` lets `dumb-factory init` provision any repo in one step and simplifies `config.json`. Note that per-step model/effort orchestration belongs to the later declarative YAML Workflows change (`0.1.0`); `init` keeps its bundled skills modular so they remain reusable building blocks. See `proposal.md` and `specs/repo-onboarding-init/spec.md`.

## Goals / Non-Goals

**Goals:**
- Single-command `dumb-factory init [--force] [--skip-labels]` onboarding.
- Clear 3-tier skill resolution: explicit config path (must exist) -> repo default path -> embedded default.
- Zero runtime external files required when running the binary anywhere.

**Non-Goals:**
- Initializing OpenSpec (users run `openspec init` directly; `dumb-factory init` prints an optional tip if `openspec/` is absent).
- Per-step model/effort workflow graphs (deferred to `0.1.0`).

## Decisions

### 1. Embedded asset package (`internal/assets`)
- Store generic, repo-agnostic default templates and skills under `internal/assets/embed/` (`//go:embed all:embed`).
- Provide `ResolveSkill(repoRoot, configuredPath, defaultRelPath, embeddedKey string) (content []byte, source string, err error)`:
  - If `configuredPath != ""` -> read `filepath.Join(repoRoot, configuredPath)` (error if missing!).
  - Else if `filepath.Join(repoRoot, defaultRelPath)` exists -> read from disk (`source = "repo"`).
  - Else -> read from `embed.FS` (`source = "embedded"`).

### 2. Clean subcommand dispatch in `main.go`
- Check `len(os.Args) > 1 && os.Args[1] == "init"` before running the default flag set; parse `init`-specific `flag.NewFlagSet("init", ...)` (`--force`, `--skip-labels`, `--repo`).
- Preserves 100% compatibility with existing flags (`dumb-factory --slots 2 --debug`).

## Risks / Trade-offs

- **Repo-specific Go checks inside generic embedded skills** → Embedded default `implement-issue` skill instructs the coder to read `AGENTS.md` for language-specific verification commands instead of hardcoding Go-only commands, while `dumb-factory`'s own `.agents/skills/implement-issue/SKILL.md` keeps its Go-specific override on disk!
