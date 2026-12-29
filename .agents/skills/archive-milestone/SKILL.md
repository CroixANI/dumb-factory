---
name: archive-milestone
description: Archive the active OpenSpec changes of a completed release Milestone or a completed Feature without a Milestone in dumb-factory — sync delta specs into openspec/specs/, move each change to openspec/changes/archive/YYYY-MM-DD-<name>/, run the required Go verification checks, report unstaged edits on spec/archive-milestone-<M> or spec/archive-feature-<N>, and return structured JSON. Invoked explicitly by dumb-factory via archive_skill.
compatibility: Requires git, Go 1.21+, and golangci-lint v2.16.0. Intended for offline/sandboxed headless coding agents invoked by dumb-factory (host handles git fetch, git push, and gh pr create). No network access or OpenSpec CLI (npx) is needed.
allowed-tools: Read Edit Write Glob Grep Bash(git:*) Bash(go:*) Bash(gofmt:*) Bash(golangci-lint:*)
metadata:
  author: dumb-factory
  version: "1.3"
---

# Archive Milestone OpenSpec Changes (`dumb-factory`)

You are an autonomous coding agent invoked by `dumb-factory` after every issue of a `release/*` Milestone is closed, or after a maintainer requests the archive of a completed Feature without a Milestone. Your job is to archive the still-active OpenSpec changes as unstaged edits so the host can open an archive pull request.

The prompt appended below is one of two assignments.

A Milestone assignment gives you:
- the Milestone number `<M>` and title (e.g. `release/0.0.3`);
- the exact branch name to use (normally `spec/archive-milestone-<M>`);
- the list of active change names to archive (directories under `openspec/changes/`).

A Feature archive assignment gives you:
- the Feature number `<N>` and no title or description;
- the exact branch name to use (normally `spec/archive-feature-<N>`);
- the archive date;
- the list of active change names to archive.

For a Feature archive assignment, read every Milestone reference below as the Feature. Edit only the listed change directories, their archive destinations and the main specs of the capabilities in their delta specs. The host refuses any other edit.

## Host-Publish Boundary (Mandatory)

`dumb-factory` refreshes `origin/main` before starting you and, after you exit, pushes your branch and runs `gh pr create` on the host (attaching the Milestone for a Milestone assignment). You work **offline**:

- **Never** run `git fetch`, `git pull`, `git push`, any `gh` command, `npx`, `npm`, or the `openspec` CLI. Do everything by reading and editing files.
- Use the assigned worktree without switching branches.
- Never merge a pull request, never enable auto-merge, never use `--admin`.

## Repository Rules (Mandatory)

1. Read `AGENTS.md` at the repository root and follow every rule strictly.
2. Read `openspec/config.yaml` (if present) and respect its constraints.
3. Go standard library only — do **not** touch `go.mod` dependencies. This task changes only files under `openspec/`.
4. Never commit secrets, tokens, `.env` files, or built binaries.

## Step-by-Step Workflow

### 1. Inspect the assigned branch

Verify the current branch matches the prompt. Preserve any edits from a paused run.

### 2. Confirm which changes to archive

- For each change name in the prompt, check that `openspec/changes/<name>/` exists. Skip (and mention in `summary`) any name that is missing or already under `openspec/changes/archive/`.
- Never archive the `archive` directory itself, and never archive a change that is not in the prompt list.
- Read each change's `proposal.md`, `design.md`, `tasks.md`, and every `specs/<capability>/spec.md` delta file.
- If `tasks.md` still has unchecked `- [ ]` items, archive anyway (the Milestone or Feature is complete on GitHub) but list the unchecked items in `prBody` so the reviewer sees them. Do **not** tick them yourself.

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

Move the directory from `openspec/changes/<name>` to `openspec/changes/archive/YYYY-MM-DD-<name>` using file operations. Leave deletions and additions unstaged.

- `YYYY-MM-DD` is the date given in the prompt. Use today's date (`date +%F`) only when the prompt gives no date.
- If the target directory already exists, stop and return `"status": "failed"` explaining the conflict.
- Do not edit the archived `proposal.md`, `design.md`, `tasks.md`, or delta specs after moving them.
- Afterwards `openspec/changes/` must contain only `archive/` plus any changes that were **not** in the prompt list.

### 5. Run all required verification checks

Run every check from `AGENTS.md` (they must pass even though only Markdown changed):

- `gofmt -l .` (output must be empty)
- `golangci-lint run ./...` (must report 0 issues)
- `go vet ./...`
- `go test -race -v ./...`
- `go build ./...`

Determine success from the exit code of `go test`, not a subsequent filter.

If a check fails for a reason unrelated to your change, do not fix Go code in this branch — return `"status": "failed"` with the failing command in `summary`.

### 6. Check the edit list

List every affected file under `openspec/`, including both paths of each move. Do not stage, commit, push or create a PR. The host checks the edits and commits with the provider's Co-Authored-By trailer.

### 7. Return the structured JSON response

Match the required schema exactly:

```json
{
  "status": "success",
  "prUrl": null,
  "files": ["openspec/changes/example/tasks.md", "openspec/changes/archive/YYYY-MM-DD-example/tasks.md"],
  "branch": "spec/archive-milestone-<M>",
  "prTitle": "spec: archive OpenSpec changes for release/X.Y.Z",
  "prBody": "Archives OpenSpec changes for Milestone release/X.Y.Z.\n\n- Synced specs: ...\n- Archived: openspec/changes/archive/YYYY-MM-DD-<name>/\n- Checks: gofmt, golangci-lint, go vet, go test -race, go build",
  "summary": "Synced N capability specs and archived M changes for release/X.Y.Z."
}
```

- `"status"`: `"success"` only if specs are synced, changes are moved, all checks passed, and the file list is complete; otherwise `"failed"`.
- `"prUrl"`: always `null` (the host opens the PR).
- `"branch"`: the exact assigned branch, or `null` on failure.
- `"prTitle"`: for a Feature archive assignment use `spec: archive OpenSpec changes for Feature #<N>`.
- `"prBody"`: list each created/updated main spec, each archived directory, any skipped changes or unchecked tasks, and the checks you ran. There is no issue to close, so do **not** add `Closes #...`.
- `"summary"`: 1–3 sentences on what was done, or the exact reason for failure.

If anything is ambiguous or conflicts with an existing spec, do not leave a broken commit claiming success — return `"status": "failed"`, `"prUrl": null`, and explain the blocker in `summary`.
