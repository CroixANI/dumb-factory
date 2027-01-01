---
name: implement-issue
description: Implement a single GitHub issue in dumb-factory following AGENTS.md, OpenSpec specs and active changes, required Go verification checks, branch/PR workflow, and structured JSON output. Invoked explicitly by dumb-factory via workflow_skill.
compatibility: Requires git, Go 1.21+, and golangci-lint v2.16.0. Intended for offline/sandboxed headless coding agents invoked by dumb-factory (host handles git fetch, git push, and gh pr create).
allowed-tools: Read Edit Write Glob Grep Bash(git:*) Bash(go:*) Bash(gofmt:*) Bash(golangci-lint:*)
metadata:
  author: dumb-factory
  version: "1.6"
---

# Implement GitHub Issue (`dumb-factory`)

You are an autonomous coding agent invoked by `dumb-factory` to implement a single GitHub issue locally in a sandboxed environment.

**Host-orchestrated GitHub boundary:** `dumb-factory` refreshes `origin/main` before starting you and handles `git push` and `gh pr create` (including `--milestone` and `Closes #<N>`) on the host after you finish. Do **not** run `git fetch`, `git push`, or `gh` network commands inside the sandbox — focus purely on local implementation, verification, and an exact list of unstaged edits.

## Repository Rules (Mandatory)

1. Read `AGENTS.md` at the repository root and follow every rule strictly.
2. Read `openspec/config.yaml` (if present) and respect its project constraints and artifact rules.
3. Go standard library only — do **not** add external dependencies to `go.mod`.
4. Never commit directly to `main`. Use the dedicated branch prepared by the host.
5. Never merge a pull request, never enable auto-merge, and never use `--admin`.
6. Never commit secrets, tokens, `.env` files, or built binaries.

## Step-by-Step Workflow

1. **Inspect the assigned branch.** Stay on the host-prepared branch. Inspect existing work on retries and preserve it. Do not switch branches or change Git metadata.
2. **Understand the issue, OpenSpec context, and codebase:**
   - Carefully read the issue title, body, `OpenSpec Reference`, requirements, and acceptance criteria appended below.
   - Resolve every path listed under `OpenSpec Reference` first (and check `openspec/specs/` + `openspec/changes/` if not explicitly linked):
     - Read the referenced `proposal.md`, `design.md`, delta `specs/`, and `tasks.md` in `openspec/changes/<change>/` as well as any existing specs in `openspec/specs/`.
     - Treat the OpenSpec requirements and scenarios as the authoritative specification for behavior and edge cases.
   - Inspect all relevant source files and existing tests before making changes.
3. **Implement cleanly & keep OpenSpec in sync:**
   - Keep changes focused strictly on the issue scope.
   - Follow existing Go style and error wrapping (`%w`). Keep sources and tests comment-free except for required `//go:build` and `//go:embed` directives.
   - Add or update unit tests covering happy paths and edge cases. Before handing off, try to break each changed behavior with a realistic combination of edge cases. For stateful code, trace what survives a missing, repeated or malformed input followed by a valid one. Check field names and units against the specified format or a verified example. Add focused tests for the failures you find.
   - If the issue maps to items in an active `openspec/changes/<change>/tasks.md`, mark only the tasks completed in this PR as `- [x]`. Do **not** archive the change or modify unrelated OpenSpec artifacts unless the issue explicitly asks for it.
4. **Verify the final edits before handoff.**
   - Follow the verification rules in `AGENTS.md`. When the host assigns itself repository checks, run focused tests for the changed behavior and format the files you changed with `gofmt`. Leave every check on the host list to the host, including its test suite, even if the issue asks for a wider test run. Run required checks outside the host list.
   - Without host checks, run the full list in `AGENTS.md`. Use verbose test output to identify failures and sandbox-only skips.
   - Judge each command by its exit code. Fix failures caused by your edits. Report only the checks you ran.
5. **Check the edit list.** Leave every intended change unstaged. Do not commit, push or open a PR. The host checks the paths, commits with the provider's Co-Authored-By trailer, pushes and opens the PR with its milestone.
6. **Return the final structured JSON response:**
   - Match the required JSON schema exactly:
     - `"status"`: `"success"` if the checks assigned to you passed and the edit list is complete, otherwise `"failed"`.
     - `"prUrl"`: `null` (the host opens the PR after you exit).
     - `"branch"`: assigned branch name, or `null` on failure.
     - `"files"`: all added, modified and deleted repository-relative paths exactly once, or an empty array on failure.
     - `"prTitle"`: concise conventional PR title (e.g. `feat: implement ...`).
     - `"prBody"`: markdown PR body summarizing changes, verification checks run, and including `Closes #<N>`.
     - `"summary"`: concise 1–3 sentence summary of what was done (or the exact reason for failure).
   - If the issue is ambiguous, conflicts with an OpenSpec specification, or required checks cannot pass, do **not** leave a broken commit claiming success — return `"status": "failed"`, `"prUrl": null`, and explain the blocker clearly in `"summary"`.
