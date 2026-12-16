# Design

## Context

`dumb-factory` v0.0.3 runs up to `slots` parallel workers inside isolated detached git worktrees, publishes branches/PRs from the host (`internal/runner/publish.go`), and automates post-task Feature/Milestone closure (`lifecycle.go`). Currently `Config.Coder` is a flat binary string and there is no automated reviewer loop before human merge. See `proposal.md` for motivation and `specs/` for behavioral requirements.

Verified headless CLI capabilities on the target host:
- `claude` (`2.1.x`): `-p --output-format json --json-schema <schema> --allowedTools ... [--model <m>] [--effort <e>]`
- `agy` (`1.5.x`): `-p --output-format json --json-schema <schema> --mode plan --sandbox [--model <m>] [--effort <e>]`
- `codex` (`0.177.x`): `codex exec -s read-only --ephemeral --output-schema <schemaFile> -o <outFile> -C <workDir> [--model <m>] -`

## Goals / Non-Goals

**Goals:**
- Provide clean nested `coder` and optional `reviewer` JSON config while preserving 100% compatibility with existing `"coder": "claude"` configs and Go stdlib-only constraints.
- Support `claude`, `antigravity`/`agy`, and `codex` as read-only headless reviewers through a clean `runner.Reviewer` interface.
- Keep the coder and reviewer fully offline/sandboxed; all GitHub PR actions (`--draft`, `gh pr comment`, `git push`, `gh pr ready`, `gh pr edit --add-label`) execute on the host.
- Partition Wave 1 tasks across disjoint files so `dumb-factory --slots 2` can build `release/0.0.4` in parallel.

**Non-Goals:**
- YAML config format (preserves Go stdlib-only zero-dependency invariant).
- Posting line-by-line GitHub PR Review API inline diffs (structured top-level PR comments via `gh pr comment` work reliably with existing PAT scopes and don't fail on hunk-offset mismatches).
- Multi-harness adapters for the coder role itself (coder remains `SubprocessCoder` with added `Model`/`Effort` flag forwarding; full coder provider adapters can build on `AgentConfig` later).

## Decisions

### 1. Backwards-compatible `AgentConfig` & `ReviewerConfig` with custom `UnmarshalJSON`
- **Decision:** Define in `internal/config/config.go`:
  ```go
  type AgentConfig struct {
      Provider string `json:"provider,omitempty"` // "claude" | "antigravity" | "agy" | "codex"
      Binary   string `json:"binary,omitempty"`   // optional override
      Model    string `json:"model,omitempty"`
      Effort   string `json:"effort,omitempty"`
      Skill    string `json:"skill,omitempty"`
  }

  type ReviewerConfig struct {
      AgentConfig
      MaxRounds int `json:"max_rounds,omitempty"`
  }
  ```
  `AgentConfig.UnmarshalJSON` checks if the trimmed JSON starts with `"` — if so, it decodes a legacy string (e.g. `"claude"` -> `Provider: "claude", Binary: "claude"`); otherwise it decodes the object form.
  `EffectiveProvider()` normalizes `"agy"` -> `"antigravity"` (or infers provider from `filepath.Base(Binary)` when `Provider` is empty). `EffectiveBinary()` returns `Binary` if set, else maps `"claude"` -> `"claude"`, `"antigravity"` -> `"agy"`, `"codex"` -> `"codex"`.
- **Rationale:** Zero breaking changes for existing `~/.config/dumb-factory/config.json` files while delivering the exact structured `coder`/`reviewer` ergonomics requested.

### 2. Multi-harness `SubprocessReviewer` in `internal/runner/reviewer.go`
- **Decision:** Define `Reviewer` interface (`Review(ctx context.Context, prompt, workDir string) (*ReviewResult, error)`), `ReviewComment` (`File`, `Line`, `Severity`, `Comment`), and `ReviewResult` (`Verdict`, `Summary`, `Comments`, plus metadata `DurationMS`, `CostUSD`, `NumTurns`, `SessionID`, `LogFile`).
- `SubprocessReviewer` switches command construction on normalized `Provider`:
  - `"claude"`: `claude -p --output-format json --json-schema <reviewJSONSchema> --allowedTools <ReadOnlyReviewerTools> --max-turns 50` (+ `--model`, `--effort` when non-empty).
  - `"antigravity"`: `agy -p --output-format json --json-schema <reviewJSONSchema> --mode plan --sandbox` (+ `--model`, `--effort` when non-empty).
  - `"codex"`: creates a `os.MkdirTemp("", "dumb-factory-codex-*")` directory (cleaned via `defer os.RemoveAll`), writes `schema.json`, runs `codex exec -s read-only --ephemeral --output-schema <schemaPath> -o <outPath> -C <workDir> [--model <m>] -`, and parses `<outPath>` (falling back to stdout if `<outPath>` is empty).
- `ParseReviewOutput(raw []byte)` unwraps `structured_output` or `result` from JSON envelopes (Claude/agy) OR parses a direct `ReviewResult` JSON object (Codex `-o`), validating `Verdict` is `"approve"` or `"request_changes"`.
- **Rationale:** Matches verified flags of all 3 installed CLIs, isolates temp files cleanly on all OSes, and reuses the existing heartbeat + `writeRunLog` transcript machinery in `internal/runner`.

### 3. Host-side PR review helpers in `internal/runner/publish.go`
- **Decision:** Extend `PublishOptions` with `Draft bool` (appends `--draft` to `gh pr create`), and add:
  - `PushBranch(workDir, branch string, logger *slog.Logger) error` (validates clean tree + commits ahead of `origin/<branch>`, runs `git -C <workDir> push origin <branch>`)
  - `CommentPR(repo, prURL, body string) error` (`gh pr comment <prURL> --repo <repo> --body <body>`)
  - `ReadyPR(repo, prURL string) error` (`gh pr ready <prURL> --repo <repo>`)
  - `AddPRLabel(repo, prURL, label string) error` (best-effort `gh label create <label> --repo <repo> --color d93f0b --force` ignored on error, followed by `gh pr edit <prURL> --repo <repo> --add-label <label>`)
  - `FormatReviewComment(round, maxRounds int, provider, model string, res *ReviewResult) string`
- **Rationale:** Keeps all GitHub mutations strictly on the host and easily unit-tested via pure formatting tests and fake command runners.

### 4. Draft PR review loop in `review_loop.go`
- **Decision:** Put the review/fix loop orchestration in a new `review_loop.go` (+ `review_loop_test.go`) in `package main`, called from `issueWorker.run` right after the initial PR is published:
  - If `cfg.Reviewer == nil || !cfg.Reviewer.Enabled()`: `Draft = false`, skip review loop, go straight to `WaitForMerge` (zero behavior change!).
  - If reviewer is enabled:
    - Initial PR is published with `Draft: true`.
    - Loop `round := 1; round <= maxRounds; round++`:
      1. Build review prompt from `cfg.Reviewer.EffectiveSkill()` + issue details + PR URL + round metadata.
      2. Call `reviewer.Review(ctx, reviewPrompt, dir)`. On error, post error note, best-effort add `needs-human-review`, and return `false` (or `true`? **IMPORTANT:** returning `true` vs `false` on `needs-human-review`: in `pool.run`, returning `false` places the issue on a 30s cooldown, AND on the next poll `OpenPRClaimedIssues` ALREADY skips the issue because its Draft PR is open! Returning `true` or `false` both prevent duplicate PRs; returning `true` avoids logging misleading `"issue placed on cooldown after failure"` when escalated cleanly to human review, while logging `"review escalated to human; leaving Draft PR open"` clearly!).
      3. Post `FormatReviewComment` via `CommentPR` (log warn if comment fails, don't abort review).
      4. If `res.Verdict == "approve"`: call `ReadyPR`, then `WaitForMerge`!
      5. If `round == maxRounds`: post escalation note, best-effort `AddPRLabel(..., "needs-human-review")`, leave PR as Draft, return so slot is released!
      6. Otherwise (`round < maxRounds`): build fix prompt (original `workflow_skill` + issue + review comments + explicit instruction to stay on current branch `<branch>`, fix the review findings, re-run `AGENTS.md` checks, and commit locally), run coder in `dir`, call `PushBranch(dir, branch, logger)`, and proceed to `round + 1`!
- **Rationale:** Keeping `review_loop.go` separate from `main.go` keeps `main.go` small and lets `review_loop_test.go` test every branch (approve round 1, fix -> approve round 2, max rounds exhausted, coder fix failure, reviewer failure) deterministically with fake interfaces.

## Risks / Trade-offs

- **`agy --mode plan --sandbox` / `claude --effort` CLI version drift** → Passing `--model` and `--effort` only when non-empty in config keeps defaults working even across CLI updates; full stdout/stderr transcripts in `log_dir` immediately reveal any flag errors.
- **Reviewer nitpicking causing wasted fix rounds** → `.agents/skills/review-pr/SKILL.md` explicitly instructs the reviewer to reserve `request_changes` for genuine bugs, spec violations, security/race issues, or missing tests, and to `approve` with optional `suggestion` comments for minor style nits.
- **Worktree branch state during fix round** → Because the fix round runs inside the **same worktree** on the **same branch**, the fix prompt explicitly instructs the coder NOT to create a new branch and to commit directly onto the active branch.
