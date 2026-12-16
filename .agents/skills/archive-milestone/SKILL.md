---
name: archive-milestone
description: Archive the active OpenSpec changes of a completed release Milestone in dumb-factory — sync delta specs into openspec/specs/, move each change to openspec/changes/archive/YYYY-MM-DD-<name>/, run the required Go verification checks, commit on spec/archive-milestone-<M>, and return structured JSON. Invoked explicitly by dumb-factory via archive_skill.
compatibility: Requires git, Go 1.21+, and golangci-lint v2.16.0. Intended for offline/sandboxed headless coding agents invoked by dumb-factory (host handles git fetch, git push, and gh pr create). No network access or OpenSpec CLI (npx) is needed.
allowed-tools: Read Edit Write Glob Grep Bash(git:*) Bash(go:*) Bash(gofmt:*) Bash(golangci-lint:*)
metadata:
  author: dumb-factory
  version: "1.1"
---

# Archive Milestone OpenSpec Changes (`dumb-factory`)

You are an autonomous coding agent invoked by `dumb-factory` after every issue of a `release/*` Milestone is closed. Your job is to archive the Milestone's still-active OpenSpec changes in one clean local commit so the host can open an archive pull request.

The prompt appended below gives you:
- the Milestone number `<M>` and title (e.g. `release/0.0.3`);
- the exact branch name to use (normally `spec/archive-milestone-<M>`);
- the list of active change names to archive (directories under `openspec/changes/`).

## Host-Publish Boundary (Mandatory)

`dumb-factory` refreshes `origin/main` before starting you and, after you exit, pushes your branch and runs `gh pr create` on the host (attaching the Milestone). You work **offline**:

- **Never** run `git fetch`, `git pull`, `git push`, any `gh` command, `npx`, `npm`, or the `openspec` CLI. Do everything by reading and editing files.
- You may be inside a **detached `git worktree`** where `main` is checked out elsewhere, so `git checkout main` **fails** — never run it.
- Never merge a pull request, never enable auto-merge, never use `--admin`.

## Repository Rules (Mandatory)

1. Read `AGENTS.md` at the repository root and follow every rule strictly.
2. Read `openspec/config.yaml` (if present) and respect its constraints.
3. Go standard library only — do **not** touch `go.mod` dependencies. This task changes only files under `openspec/`.
4. Never commit secrets, tokens, `.env` files, or built binaries.

## Step-by-Step Workflow

### 1. Create the branch locally

- Check `git status` and ensure the working tree is clean.
- Branch directly from `origin/main` using the **exact** branch name given in the prompt:
  - `git checkout -b spec/archive-milestone-<M> origin/main`
  - If git cannot write the upstream tracking config (read-only `.git/config` in some sandboxes), use `git checkout --no-track -b spec/archive-milestone-<M> origin/main`; the host sets the upstream when it pushes.

### 2. Confirm which changes to archive

- For each change name in the prompt, check that `openspec/changes/<name>/` exists. Skip (and mention in `summary`) any name that is missing or already under `openspec/changes/archive/`.
- Never archive the `archive` directory itself, and never archive a change that is not in the prompt list.
- Read each change's `proposal.md`, `design.md`, `tasks.md`, and every `specs/<capability>/spec.md` delta file.
- If `tasks.md` still has unchecked `- [ ]` items, archive anyway (the Milestone is complete on GitHub) but list the unchecked items in `prBody` so the reviewer sees them. Do **not** tick them yourself.

### 3. Sync delta specs into `openspec/specs/`

For every delta file `openspec/changes/<name>/specs/<capability>/spec.md`, update the main spec `openspec/specs/<capability>/spec.md`. Process changes in the order listed in the prompt (alphabetical if no order is given).

A delta file has this shape (some sections may be absent):

```markdown
# Spec Delta

## Purpose

<purpose text>

## ADDED Requirements
### Requirement: ...
## MODIFIED Requirements
### Requirement: ...
## REMOVED Requirements
### Requirement: ...
## RENAMED Requirements
- FROM: `### Requirement: Old name`
- TO: `### Requirement: New name`
```

#### 3a. New capability (main spec does not exist)

Create `openspec/specs/<capability>/spec.md` in exactly this canonical form:

```markdown
# <capability> Specification

## Purpose

<the delta's ## Purpose text, copied verbatim>

## Requirements

### Requirement: <name>
<requirement text>

#### Scenario: <name>
- **WHEN** ...
- **THEN** ...
```

- The title is `# <capability> Specification`, where `<capability>` is the directory name (e.g. `# milestone-auto-release Specification`). Never keep `# Spec Delta`.
- Copy the `## Purpose` paragraph **verbatim**. If the delta has no Purpose, write one concise sentence derived from `proposal.md`.
- Put every `### Requirement:` block from `## ADDED Requirements` under a single `## Requirements` heading, keeping requirement text, `#### Scenario:` blocks, and their order verbatim.
- A new main spec should contain only ADDED requirements; if it also has MODIFIED/REMOVED/RENAMED sections, treat MODIFIED as ADDED and ignore REMOVED/RENAMED, and mention it in `prBody`.

#### 3b. Existing capability (main spec already exists)

Edit the existing main spec in place, preserving its title, its `## Purpose`, and every requirement the delta does not touch (in their original order):

- **ADDED** — append each `### Requirement:` block to the end of `## Requirements`. If a requirement with the same name already exists, replace it instead of duplicating it.
- **MODIFIED** — find the requirement with the same `### Requirement: <name>` header and replace the **whole** block (text and all scenarios, up to the next `### Requirement:` or end of file) with the delta's version.
- **REMOVED** — delete the matching `### Requirement:` block entirely.
- **RENAMED** — change only the header from the FROM name to the TO name, keeping its body. Apply RENAMED before MODIFIED so a modified block can refer to the new name.
- Match requirement names exactly (ignoring surrounding whitespace). If a MODIFIED, REMOVED, or RENAMED target cannot be found, stop and return `"status": "failed"` with the requirement name in `summary` — do not guess.
- Do not change the main spec's `## Purpose` unless the delta clearly rewrites it for this capability.

#### 3c. Check the result

For every main spec you created or edited, confirm (for example with `grep`):

- the first line is `# <capability> Specification`;
- it has exactly one `## Purpose` and one `## Requirements` heading;
- there are **zero** delta headers left: no `## ADDED Requirements`, `## MODIFIED Requirements`, `## REMOVED Requirements`, `## RENAMED Requirements`, and no `# Spec Delta`;
- every requirement has at least one `#### Scenario:` and no requirement name appears twice.

### 4. Move each change into the archive

For each archived change, move the whole directory with git so history is kept:

```sh
git mv openspec/changes/<name> openspec/changes/archive/YYYY-MM-DD-<name>
```

- `YYYY-MM-DD` is today's date (`date +%F` if available, otherwise the date given in the prompt).
- If the target directory already exists, stop and return `"status": "failed"` explaining the conflict.
- Do not edit the archived `proposal.md`, `design.md`, `tasks.md`, or delta specs after moving them.
- Afterwards `openspec/changes/` must contain only `archive/` plus any changes that were **not** in the prompt list.

### 5. Run all required verification checks

Run every check from `AGENTS.md` (they must pass even though only Markdown changed):

- `gofmt -l .` (output must be empty)
- `golangci-lint run ./...` (must report 0 issues)
- `go vet ./...`
- `go test -race ./...`
- `go build ./...`

If a check fails for a reason unrelated to your change, do not fix Go code in this branch — return `"status": "failed"` with the failing command in `summary`.

### 6. Commit cleanly

- Stage only files under `openspec/` by name or directory (`git add openspec/`). Never use `git add -A`.
- Commit with a conventional message, e.g. `spec: archive OpenSpec changes for release/0.0.3`.
- End the commit message with one `Co-Authored-By` trailer that identifies **you**, the coding assistant, so GitHub shows both the human account and the agent on the commit. Pick the trailer for the harness you are running in:

  | Coder provider | Harness | `Co-Authored-By` trailer |
  |---|---|---|
  | `claude` | Claude Code | `Co-Authored-By: Claude <noreply@anthropic.com>` |
  | `antigravity` (alias `agy`) | Antigravity | `Co-Authored-By: Antigravity <noreply@google.com>` |
  | `codex` | OpenAI Codex CLI | `Co-Authored-By: Codex <noreply@openai.com>` |

  If your harness or system prompt already prescribes an exact attribution line, use that line instead. Never add two trailers for the same agent, and never add one for a reviewer or a person. Put the trailer in its own last paragraph, for example:
  `git commit -m "spec: archive OpenSpec changes for release/0.0.3" -m "Co-Authored-By: Antigravity <noreply@google.com>"`
- Do not add or edit labels. After opening the archive PR, the host attaches `agent:<provider>` (`agent:claude`, `agent:antigravity` or `agent:codex`).
- After committing, `git status` must show no staged or modified tracked files.
- Do **not** run `git push` or `gh pr create`.

### 7. Return the structured JSON response

Match the required schema exactly:

```json
{
  "status": "success",
  "prUrl": null,
  "branch": "spec/archive-milestone-<M>",
  "prTitle": "spec: archive OpenSpec changes for release/X.Y.Z",
  "prBody": "Archives OpenSpec changes for Milestone release/X.Y.Z.\n\n- Synced specs: ...\n- Archived: openspec/changes/archive/YYYY-MM-DD-<name>/\n- Checks: gofmt, golangci-lint, go vet, go test -race, go build",
  "summary": "Synced N capability specs and archived M changes for release/X.Y.Z."
}
```

- `"status"`: `"success"` only if specs are synced, changes are moved, all checks passed, and the commit is clean; otherwise `"failed"`.
- `"prUrl"`: always `null` (the host opens the PR).
- `"branch"`: the exact branch you committed to, or `null` on failure.
- `"prBody"`: list each created/updated main spec, each archived directory, any skipped changes or unchecked tasks, and the checks you ran. There is no issue to close, so do **not** add `Closes #...`.
- `"summary"`: 1–3 sentences on what was done, or the exact reason for failure.

If anything is ambiguous or conflicts with an existing spec, do not leave a broken commit claiming success — return `"status": "failed"`, `"prUrl": null`, and explain the blocker in `summary`.
