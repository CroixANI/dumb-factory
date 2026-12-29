# Repository Setup Guide for `dumb-factory`

This guide explains how to prepare a target GitHub repository so `dumb-factory` can pick unblocked issues, run a coding agent cleanly, and integrate with OpenSpec and multi-harness skills.

---

## 1. Skills Layout (`.agents/skills/` + Harness Symlinks)

Store repository skills under `.agents/skills/` as the **single source of truth**:

```text
.agents/
  skills/
    implement-issue/
      SKILL.md                  # Workflow skill passed explicitly via config.json (workflow_skill)
    archive-milestone/
      SKILL.md                  # Milestone archive skill passed explicitly via config.json (archive_skill)
    review-pr/
      SKILL.md                  # Read-only PR review skill passed explicitly via config.json (reviewer.skill)
    openspec/                   # OpenSpec core skills (when using OpenSpec)
    openspec-propose/
    openspec-apply-change/
    ...
```

### How `dumb-factory` uses `workflow_skill` vs interactive skills

- **`implement-issue/SKILL.md`** is **invoked explicitly** by `dumb-factory`. The host reads the configured `workflow_skill` from the primary checkout, appends the issue details and passes the prompt to the configured coder. Claude and Codex receive it on stdin. Headless Antigravity uses a prompt argument or stream-json stdin for large prompts. The ACP coder receives the workflow in its turn assignment. The factory reads the file directly, so the workflow works without a `.claude/skills/` symlink. Keep its YAML frontmatter (`name`, `description`, `compatibility`, `allowed-tools`, `metadata`) compliant with the [Agent Skills Specification](https://agentskills.io/specification).
- **Interactive skills** (such as the OpenSpec skills installed by `openspec init`) are discovered by Antigravity and Codex from `.agents/skills/`, and by Claude Code via **relative symlinks** in `.claude/skills/` pointing to `../../.agents/skills/<skill>`.

> **Windows note:** Git relative symlinks (`mode 120000`) used for OpenSpec `.claude/skills/` require `git config core.symlinks true` and Windows Developer Mode (or symlink privilege). `dumb-factory` reads `workflow_skill` directly from its configured path (`.agents/skills/implement-issue/SKILL.md`), so the factory loop works even without symlinks.

### What `implement-issue/SKILL.md` should cover

- Repository rules (`AGENTS.md`, `openspec/config.yaml`, forbidden actions like merging PRs or committing secrets).
- Staying on the assigned branch and reporting every edit without staging or committing.
- Reading relevant OpenSpec specs/changes (`openspec/specs/`, `openspec/changes/`) and keeping active `tasks.md` checkboxes in sync.
- Mandatory verification commands (formatter, linter, static analysis, tests, build).
- Linking every PR to both its **Development** issue and **Milestone** (see below).
- Returning the exact JSON schema expected by `dumb-factory`:

```json
{
  "status": "success",
  "prUrl": null,
  "branch": "work/issue-42-example",
  "files": ["example.go"],
  "prTitle": "feat: short description",
  "prBody": "Summary of changes and checks.\n\nCloses #42",
  "summary": "Concise summary of the implemented change."
}
```

For ACP coding, leave the same unstaged edits and pass this result object to the turn's `submit_result` tool with the attempt ID supplied in the prompt. Call it once and end the turn. A skill's `allowed-tools` list cannot expand the factory's ACP permissions. Choose tasks whose edits fit the [coder permission policy](agent-runtime.md#acp-coder-turns).

### What `archive-milestone/SKILL.md` should cover

`archive-milestone/SKILL.md` always runs through the headless coder, including when issue coding uses ACP. With `auto_close_milestone` and `auto_archive_openspec` enabled, `dumb-factory` runs it (from the `archive_skill` path, default `.agents/skills/archive-milestone/SKILL.md`) when a `release/*` Milestone has no open issues but still references active OpenSpec changes. Like `implement-issue`, it is read from its configured path, so it needs no `.claude/skills/` symlink, and its frontmatter must follow the [Agent Skills Specification](https://agentskills.io/specification).

The skill should cover:

- The same offline host-publish boundary: no `git fetch`, `git push`, `gh`, or `npx`/`openspec` CLI inside the sandbox, and no `git checkout main`. The host creates the archive branch.
- Canonical spec sync without the OpenSpec CLI:
  - a new main spec `openspec/specs/<capability>/spec.md` starts with `# <capability> Specification`, keeps the delta's `## Purpose` verbatim, and lists requirements under `## Requirements`;
  - an existing main spec gets `ADDED`/`MODIFIED`/`REMOVED`/`RENAMED` requirements applied in place, keeping untouched requirements;
  - no delta headers (`## ADDED Requirements`, `# Spec Delta`, …) may remain.
- Moving each change without staging to `openspec/changes/archive/YYYY-MM-DD-<name>/`.
- The same `AGENTS.md` verification checks, a complete list of unstaged paths, and the same JSON output as `implement-issue` (`prUrl: null`, no `Closes #` because there is no issue). The host opens the PR on the Milestone, waits for a human to merge it, and only then closes the Milestone.

### What `review-pr/SKILL.md` should cover

`review-pr/SKILL.md` is the third explicitly invoked skill. When a headless `reviewer` is configured in `config.json`, `dumb-factory` opens the PR as a Draft and runs a headless reviewer in the same worktree. The prompt includes the skill (from `reviewer.skill`, default `.agents/skills/review-pr/SKILL.md`), the issue, the PR URL and the round number (`R/N`). Claude and Codex also receive a [host-verified review inventory](architecture.md#reviewer-interface--harness-adapters). The factory reads the skill from the configured path without a `.claude/skills/` symlink. Its frontmatter must follow the [Agent Skills Specification](https://agentskills.io/specification).

An ACP reviewer uses built-in review instructions and inspects the pinned checkout independently of the coder session. [ACP review setup](tool-setup.md#opt-in-antigravity-acp-review)

For headless review, Claude receives an `--allowedTools` list for read-only inspection, Codex uses the `read-only` sandbox and Antigravity uses sandboxed plan mode and receives evidence collected by the host, including the complete text diff and the contents of referenced OpenSpec documents. Its prompt instructs it to use that evidence without calling tools. See the [reviewer adapters](architecture.md#reviewer-interface--harness-adapters) for the exact CLI flags and result formats.

The skill should cover:

- A strictly **read-only** boundary: never edit files, change git state (commit, checkout, stash, push, fetch), or run `gh`. Only reading files and `git diff`/`git log`/`git status`/`git show` are allowed; the host posts the comment, re-runs the coder for fixes, pushes, and promotes the PR.
- Read the full diff using the commands from the [pinned inventory](architecture.md#reviewer-interface--harness-adapters) when supplied. If the host supplies neither an inventory nor the diff, use `git diff origin/main...HEAD`. Inspect `AGENTS.md`, `openspec/config.yaml`, the OpenSpec proposal, design, specs and tasks referenced by the issue, tests, concurrency and race safety, error wrapping with `%w`, edge cases, and security.
- Verdict calibration to avoid wasted fix rounds: `request_changes` only for genuine bugs, spec or `AGENTS.md` violations, security/race hazards, or missing tests; `approve` (with optional `suggestion` comments) for minor nits.
- The exact JSON output contract parsed by `dumb-factory`:

```json
{
  "verdict": "request_changes",
  "summary": "Overall assessment of the PR.",
  "comments": [
    { "file": "internal/delivery/publisher.go", "line": 42, "severity": "major", "comment": "What to fix and why." }
  ]
}
```

`verdict` is `approve` or `request_changes`; `severity` is one of `critical`, `major`, `minor`, `suggestion` (only `suggestion` is allowed with `approve`).

### PR Milestone and Development links

`dumb-factory` pushes the coder's branch and opens the pull request from the host, and every PR it creates links both:

- **Development** — `Closes #<N>` in the PR body. It fills GitHub's Development sidebar, closes the issue on merge, and lets `dumb-factory` detect issues already claimed by open PRs. The skill asks the coder to put it in `prBody`; the host appends it if missing.
- **Milestone** — `gh pr create --milestone "<milestone-title>"` whenever the issue has a milestone. The host resolves the issue's milestone via `gh` and passes its title to `--milestone`; when the coder prompt carries a `**Milestone:** <title>` line, that same title is used.

---

## 2. OpenSpec Integration (Optional, Recommended)

Initialize [OpenSpec](https://github.com/Fission-AI/openspec) in project scope for Claude Code, Antigravity, and Codex:

```sh
npx @fission-ai/openspec@latest init \
  --tools claude,antigravity,codex \
  --scope project
```

This creates:
- `openspec/config.yaml` — add non-inferable project constraints (`context`) and task rules (`rules.tasks`).
- `openspec/specs/` and `openspec/changes/` — specs and active change proposals.
- `.agents/skills/openspec*` and relative symlinks under `.claude/skills/openspec*`.

When planning work:
1. Draft the change proposal, design, delta specs, and tasks with OpenSpec (`openspec/changes/<change-name>/`).
2. Link OpenSpec across all three GitHub layers so the configured coder has specific requirements when it runs with `implement-issue/SKILL.md`:
   - **Milestone description**: list the OpenSpec change(s) included in the release (e.g. `OpenSpec: openspec/changes/<change-name>/`).
   - **Feature issue** (`OpenSpec Reference` field): link the change folder and capability specs.
   - **Task issue** (`OpenSpec Reference` field): link the exact spec requirement(s) and `tasks.md` item(s) implemented by that PR.

---

## 3. GitHub Issue Hierarchy, Templates, and Labels

On personal GitHub accounts (where native Organization Issue Types are unavailable), model work with **Milestones -> Features -> Tasks**:

- **Milestones**: releases or major ideas (e.g. `release/0.0.2` or `release/0.0.2 — Short name`).
- **Feature issues** (`type:feature`): parent tracking issues grouping child tasks; `dumb-factory` **always skips** issues labeled `type:feature`.
- **Task / Bug issues** (`type:task`, `type:bug`): atomic issues scoped to a single PR.
- **Ready gate** (`agent:ready`): mandatory for [public and internal issues](first-run.md#public-issue-approval). On private repositories, set `issue_label: "agent:ready"` to require this label.

### Create the standard labels

```sh
REPO="owner/repo"
gh label create "type:feature" --repo "$REPO" --color "1d76db" --description "Parent feature grouping related tasks under a milestone" --force
gh label create "type:task"    --repo "$REPO" --color "0e8a16" --description "Atomic engineering task ready for a single PR" --force
gh label create "type:bug"     --repo "$REPO" --color "d93f0b" --description "Defect or unexpected behavior" --force
gh label create "agent:ready"  --repo "$REPO" --color "5319e7" --description "Approved and ready for dumb-factory execution" --force
```

### Add Issue & PR templates

Add structured templates to `.github/`:
- `.github/ISSUE_TEMPLATE/config.yml` (`blank_issues_enabled: false`)
- `.github/ISSUE_TEMPLATE/feature.yml` (auto-applies `type:feature`)
- `.github/ISSUE_TEMPLATE/task.yml` (auto-applies `type:task`, includes `Blocked by #NNN` field and verification checks)
- `.github/ISSUE_TEMPLATE/bug.yml` (auto-applies `type:bug`)
- `.github/PULL_REQUEST_TEMPLATE.md` (includes `Closes #` and verification checklist)

### Expressing dependencies between issues

`dumb-factory` checks **both** sources (logical OR):
1. GitHub's native **Blocked by** issue relationship (GraphQL `Issue.blockedBy`).
2. `Blocked by #NNN` lines in the issue body (case-insensitive, one per blocker).

An issue is skipped while any referenced blocking issue remains `OPEN`.

---

## 4. Repository Rules & CI

1. Add an `AGENTS.md` at the repo root listing exact pre-PR verification commands and safety rules (branch + PR only, never merge, never commit secrets).
2. Add CI workflows (`.github/workflows/ci.yml`) that run the same verification commands on every pull request.
3. *(Optional)* Add milestone-triggered releases (`.github/workflows/release.yml` with `on: milestone: types: [closed]`) so closing a `release/X.Y.Z` milestone with `0` open issues verifies `main`, builds artifacts, tags `release/X.Y.Z`, and creates a GitHub Release automatically.
