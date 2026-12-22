---
name: implement-issue
description: Implement a single GitHub issue in dumb-factory following AGENTS.md, OpenSpec specs and active changes, required Go verification checks, branch/PR workflow, and structured JSON output. Invoked explicitly by dumb-factory via workflow_skill.
compatibility: Requires git, Go 1.21+, and golangci-lint v2.16.0. Intended for offline/sandboxed headless coding agents invoked by dumb-factory (host handles git fetch, git push, and gh pr create).
allowed-tools: Read Edit Write Glob Grep Bash(git:*) Bash(go:*) Bash(gofmt:*) Bash(golangci-lint:*)
metadata:
  author: dumb-factory
  version: "1.3"
---

# Implement GitHub Issue (`dumb-factory`)

You are an autonomous coding agent invoked by `dumb-factory` to implement a single GitHub issue locally in a sandboxed environment.

**Host-orchestrated GitHub boundary:** `dumb-factory` refreshes `origin/main` before starting you and handles `git push` and `gh pr create` (including `--milestone` and `Closes #<N>`) on the host after you finish. Do **not** run `git fetch`, `git push`, or `gh` network commands inside the sandbox — focus purely on local implementation, verification, and a clean local commit on your feature branch.

## Repository Rules (Mandatory)

1. Read `AGENTS.md` at the repository root and follow every rule strictly.
2. Read `openspec/config.yaml` (if present) and respect its project constraints and artifact rules.
3. Go standard library only — do **not** add external dependencies to `go.mod`.
4. Never commit directly to `main`. Always create a dedicated branch from `origin/main`.
5. Never merge a pull request, never enable auto-merge, and never use `--admin`.
6. Never commit secrets, tokens, `.env` files, or built binaries.

## Step-by-Step Workflow

1. **Inspect state & create feature branch locally:**
   - Check `git status` and ensure the working tree is clean.
   - `dumb-factory` may start you inside an isolated **detached `git worktree`** (prepared at `origin/main` under its per-process runtime directory). In that worktree `main` is usually already checked out by the primary repository, so `git checkout main` **fails** — never run it.
   - Branch directly from `origin/main` instead:
     - `git checkout -b feat/issue-<N>-<short-slug> origin/main` (or `fix/issue-<N>-<short-slug>` for bugs).
   - `origin/main` is already refreshed by the host (`git fetch origin main` runs on the host before you start). Do **not** run `git fetch` in the sandbox; only when running outside `dumb-factory` with network access, use `git fetch origin main && git checkout -b feat/issue-<N>-<short-slug> origin/main`.
   - If `git checkout -b` cannot write the upstream tracking config (read-only `.git/config` in some sandboxes), use `git checkout --no-track -b <branch> origin/main`; the host sets the upstream when it pushes.
2. **Understand the issue, OpenSpec context, and codebase:**
   - Carefully read the issue title, body, `OpenSpec Reference`, requirements, and acceptance criteria appended below.
   - Resolve every path listed under `OpenSpec Reference` first (and check `openspec/specs/` + `openspec/changes/` if not explicitly linked):
     - Read the referenced `proposal.md`, `design.md`, delta `specs/`, and `tasks.md` in `openspec/changes/<change>/` as well as any existing specs in `openspec/specs/`.
     - Treat the OpenSpec requirements and scenarios as the authoritative specification for behavior and edge cases.
   - Inspect all relevant source files and existing tests before making changes.
3. **Implement cleanly & keep OpenSpec in sync:**
   - Keep changes focused strictly on the issue scope.
   - Follow existing Go style and error wrapping (`%w`). Keep sources and tests comment-free except for required `//go:build` and `//go:embed` directives. Run `go test -run '^TestSourceComments' .`.
   - Add or update unit tests covering happy paths and edge cases.
   - If the issue maps to items in an active `openspec/changes/<change>/tasks.md`, mark only the tasks completed in this PR as `- [x]`. Do **not** archive the change or modify unrelated OpenSpec artifacts unless the issue explicitly asks for it.
4. **Run all required verification checks before committing:**
   - `gofmt -l .` (output must be empty)
   - `golangci-lint run ./...` (must report 0 issues)
   - `go vet ./...`
   - `go test -race ./...`
   - `go build ./...`
   - Fix any failure before proceeding.
5. **Commit cleanly on your feature branch:**
   - Stage only intended files (`git status` must show zero untracked binaries, secrets, or leftover modifications after committing).
   - Commit with a clear conventional commit message (e.g. `feat: ...`, `fix: ...`).
   - **Commit attribution (`Co-Authored-By`):** end every commit message (including review-fix commits) with one `Co-Authored-By` trailer that identifies **you**, the coding assistant, so GitHub shows both the human account and the agent on the commit. See [Commit Attribution](#commit-attribution-co-authored-by) for the per-provider trailer.
   - Do **not** run `git push` or `gh pr create` — `dumb-factory` pushes your branch and opens the pull request from the host.
   - **PR linking (Development + Milestone):** every pull request for an issue MUST link both:
     - **Development:** `Closes #<N>` in the PR body (populates GitHub's Development sidebar and auto-closes the issue on merge). Always include it in your `"prBody"`; the host also appends it if missing.
     - **Milestone:** when the issue prompt includes a `**Milestone:** <title>` line, the PR MUST be created with `--milestone "<title>"`. The host passes it automatically (falling back to the issue's milestone via `gh`).
     - Only if you are explicitly asked to open the PR yourself (outside the `dumb-factory` host boundary), run:
       `gh pr create --base main --head <branch> --title "<prTitle>" --body "<prBody with Closes #<N>>" [--milestone "<milestone-title>"]` — include `--milestone` whenever the issue specifies a Milestone.
6. **Return the final structured JSON response:**
   - Match the required JSON schema exactly:
     - `"status"`: `"success"` if all checks passed and the commit is clean on your feature branch, otherwise `"failed"`.
     - `"prUrl"`: `null` (the host opens the PR after you exit).
     - `"branch"`: exact git branch name you committed to, or `null` on failure.
     - `"prTitle"`: concise conventional PR title (e.g. `feat: implement ...`).
     - `"prBody"`: markdown PR body summarizing changes, verification checks run, and including `Closes #<N>`.
     - `"summary"`: concise 1–3 sentence summary of what was done (or the exact reason for failure).
   - If the issue is ambiguous, conflicts with an OpenSpec specification, or required checks cannot pass, do **not** leave a broken commit claiming success — return `"status": "failed"`, `"prUrl": null`, and explain the blocker clearly in `"summary"`.

## Commit Attribution (`Co-Authored-By`)

`dumb-factory` runs this skill with whichever coder provider is configured (`claude`, `antigravity`/`agy` or `codex`). The host does not rewrite commits, so you add the attribution yourself. Pick the trailer for the harness you are running in:

| Coder provider | Harness | `Co-Authored-By` trailer |
|---|---|---|
| `claude` | Claude Code | `Co-Authored-By: Claude <noreply@anthropic.com>` |
| `antigravity` (alias `agy`) | Antigravity | `Co-Authored-By: Antigravity <noreply@google.com>` |
| `codex` | OpenAI Codex CLI | `Co-Authored-By: Codex <noreply@openai.com>` |

Rules:

- If your harness or system prompt already prescribes an exact attribution line (for example, Claude Code naming a specific model), use that line **instead of** the table entry. Never add two trailers for the same agent.
- Put the trailer in the last paragraph of the message, separated from the body by a blank line, for example:
  `git commit -m "feat: add provider-aware coder" -m "Co-Authored-By: Codex <noreply@openai.com>"`
- Do not add trailers for the reviewer, for other agents, or for people. The human author stays the commit author.
- GitHub shows a second avatar only when the trailer email belongs to a GitHub account. The trailer still records the agent in `git log` either way.

Pull requests get the matching label from the host, not from you. After it opens the PR, `dumb-factory` attaches `agent:<provider>` (`agent:claude`, `agent:antigravity` — also for `agy` — or `agent:codex`). Do not add, create or edit labels yourself.
