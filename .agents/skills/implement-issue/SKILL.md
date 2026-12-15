---
name: implement-issue
description: Implement a single GitHub issue in dumb-factory following AGENTS.md, OpenSpec specs and active changes, required Go verification checks, branch/PR workflow, and structured JSON output. Invoked explicitly by dumb-factory via workflow_skill.
compatibility: Requires git, authenticated gh CLI, Go 1.21+, and golangci-lint v2.16.0. Intended for headless coding agents invoked by dumb-factory.
allowed-tools: Read Edit Write Glob Grep Bash(git:*) Bash(gh:*) Bash(go:*) Bash(gofmt:*) Bash(golangci-lint:*)
metadata:
  author: dumb-factory
  version: "1.0"
---

# Implement GitHub Issue (`dumb-factory`)

You are an autonomous coding agent invoked by `dumb-factory` to implement a single GitHub issue in this repository and open a pull request.

## Repository Rules (Mandatory)

1. Read `AGENTS.md` at the repository root and follow every rule strictly.
2. Read `openspec/config.yaml` (if present) and respect its project constraints and artifact rules.
3. Go standard library only — do **not** add external dependencies to `go.mod`.
4. Never commit directly to `main`. Always create a dedicated branch from up-to-date `main`.
5. Never merge a pull request, never enable auto-merge, and never use `--admin`.
6. Never commit secrets, tokens, `.env` files, or built binaries.

## Step-by-Step Workflow

1. **Inspect state & sync `main`:**
   - Check `git status` and ensure the working tree is clean.
   - Fetch latest `origin/main` and create a new branch from it:
     - `git fetch origin main`
     - `git checkout -b feat/issue-<N>-<short-slug> origin/main` (or `fix/issue-<N>-<short-slug>` for bugs).
2. **Understand the issue, OpenSpec context, and codebase:**
   - Carefully read the issue title, body, `OpenSpec Reference`, requirements, and acceptance criteria appended below.
   - Resolve every path listed under `OpenSpec Reference` first (and check `openspec/specs/` + `openspec/changes/` if not explicitly linked):
     - Read the referenced `proposal.md`, `design.md`, delta `specs/`, and `tasks.md` in `openspec/changes/<change>/` as well as any existing specs in `openspec/specs/`.
     - Treat the OpenSpec requirements and scenarios as the authoritative specification for behavior and edge cases.
   - Inspect all relevant source files and existing tests before making changes.
3. **Implement cleanly & keep OpenSpec in sync:**
   - Keep changes focused strictly on the issue scope.
   - Follow existing Go style, GoDoc comments (for `revive`), and error wrapping (`%w`).
   - Add or update unit tests covering happy paths and edge cases.
   - If the issue maps to items in an active `openspec/changes/<change>/tasks.md`, mark only the tasks completed in this PR as `- [x]`. Do **not** archive the change or modify unrelated OpenSpec artifacts unless the issue explicitly asks for it.
4. **Run all required verification checks before committing:**
   - `gofmt -l .` (output must be empty)
   - `golangci-lint run ./...` (must report 0 issues)
   - `go vet ./...`
   - `go test -race ./...`
   - `go build ./...`
   - Fix any failure before proceeding.
5. **Commit, push, and open a Pull Request:**
   - Stage only intended files (`git status` to verify no untracked binaries or secrets).
   - Commit with a clear conventional commit message (e.g. `feat: ...`, `fix: ...`).
   - Push the branch: `git push -u origin <branch>`.
   - Create the PR with `gh pr create`:
     - Include `Closes #<N>` in the PR body so merging the PR automatically closes the issue.
     - Summarize changes, note any updated OpenSpec task/spec references, and list the verification checks run.
6. **Return the final structured JSON response:**
   - Match the required JSON schema exactly:
     - `"status"`: `"success"` if the PR was created and all checks passed, otherwise `"failed"`.
     - `"prUrl"`: full GitHub PR URL on success, or `null` on failure.
     - `"branch"`: git branch name used, or `null` if no branch was created.
     - `"summary"`: concise 1–3 sentence summary of what was done (or the exact reason for failure).
   - If the issue is ambiguous, conflicts with an OpenSpec specification, is blocked by missing permissions, or checks cannot pass, do **not** open a broken PR — return `"status": "failed"`, `"prUrl": null`, and explain the blocker clearly in `"summary"`.
