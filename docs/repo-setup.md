# Repository Setup Guide for `dumb-factory`

This guide explains how to prepare a target GitHub repository so `dumb-factory` can pick unblocked issues and run a coding agent on them. A repository needs no factory files. Skills, OpenSpec and templates are optional.

---

## What the factory needs and writes

**Host tools.** The factory needs Git, an authenticated `gh` and the configured agent CLIs on the machine where it runs. It needs no OpenSpec CLI, Go or Node.js. The tools that the repository's own setup commands and checks call, such as `npm`, `uv` or `cargo`, must be installed on the same machine. See [prerequisites](tool-setup.md#1-prerequisites).

**Repository.** The minimum is a GitHub repository with issues, a local clone whose `origin` points to it, and a configuration file outside the clone. The coder works from the [built-in skills](tool-setup.md#skill-resolution). Declare the build and test commands in the [`repository` block](tool-setup.md#repository-commands) of the configuration, so that the host runs them before it publishes work.

**Writes.** Startup installs no skills, workflow files or GitHub templates and creates no labels. The factory writes to the repository only through normal task work:

- issue branches, host commits and pull requests that close their issues;
- review, escalation and repair comments, and the labels `agent:<provider>`, `model:<name>`, `effort:<level>` and `automation-stopped` on pull requests, created when missing;
- pushes of review fixes, CI fixes and conflict repairs to its own pull requests;
- with [lifecycle options](tool-setup.md#configuration-reference) enabled, closed Features and Milestones, and archive pull requests.

---

## 1. Skills

The factory reads one skill per role and puts it at the start of the prompt:

| Skill | Role |
|---|---|
| `implement-issue` | Issue work and CI repairs |
| `fix-review` | Review fixes |
| `resolve-conflict` | Conflict repairs of issue work |
| `review-pr` | Headless reviews |
| `archive-milestone` | Milestone and Feature archives, and their repairs |

Each skill is built into the binary. To change one for a repository, commit a file on the main branch. For each skill the host takes the first match from the main checkout:

1. The configured path: `workflow_skill`, `reviewer.skill` or `archive_skill`.
2. `.dumb-factory/skills/<name>.md`.
3. `.agents/skills/<name>/SKILL.md`.
4. The built-in skill.

```text
.dumb-factory/
  skills/
    implement-issue.md          # Replaces the built-in implement-issue skill
    review-pr.md                # Replaces the built-in review-pr skill
.agents/
  skills/
    archive-milestone/
      SKILL.md                  # Used when .dumb-factory/skills/archive-milestone.md is absent
```

A configured path that is missing, an empty or unreadable file and a path outside the repository stop that step before its agent starts. See [Skill resolution](tool-setup.md#skill-resolution) for the log line and errors.

The factory reads a skill file directly and passes its text in the prompt. Claude and Codex receive it on stdin. Headless Antigravity uses a prompt argument or stream-json stdin for large prompts. The ACP coder receives it in its turn assignment. A skill needs no `.claude/skills/` symlink and no frontmatter. Interactive skills, such as the OpenSpec skills installed by `openspec init`, are a separate matter: Antigravity and Codex discover them in `.agents/skills/`, and Claude Code through relative symlinks in `.claude/skills/` that point to `../../.agents/skills/<skill>`.

> **Windows note:** Git relative symlinks (`mode 120000`) for interactive skills in `.claude/skills/` require `git config core.symlinks true` and Windows Developer Mode (or symlink privilege). The factory reads its skills directly, so it works without symlinks.

### What `implement-issue/SKILL.md` should cover

A custom `implement-issue` skill replaces the built-in procedure. The host still adds the issue, the branch, the [declared checks](tool-setup.md#coder-permissions) and the response format to the prompt. The skill should cover:

- Repository rules (`AGENTS.md`, forbidden actions like merging PRs or committing secrets) and, if the repository uses it, `openspec/config.yaml`.
- Staying on the assigned branch and reporting every edit without staging or committing.
- Reading the specifications that the issue links, such as OpenSpec changes, and keeping their task lists in sync.
- Running the checks that the prompt lists and the repository rules name.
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

For ACP coding, leave the same unstaged edits and pass this result object to the turn's `submit_result` tool with the attempt ID supplied in the prompt. Call it once and end the turn. A skill's `allowed-tools` list cannot expand the factory's permissions. Choose tasks whose edits fit the [coder permission policy](agent-runtime.md#acp-coder-turns).

### What `archive-milestone/SKILL.md` should cover

`archive-milestone` always runs through the headless coder, including when issue coding uses ACP. With `auto_close_milestone` and `auto_archive_openspec` enabled, `dumb-factory` runs it when a `release/*` Milestone has no open issues but still references active OpenSpec changes. `dumb-factory archive --feature` runs it for a completed Feature. A custom skill should cover:

- The same offline host-publish boundary: no `git fetch`, `git push`, `gh`, or `npx`/`openspec` CLI inside the sandbox, and no `git checkout main`. The host creates the archive branch.
- Canonical spec sync without the OpenSpec CLI:
  - a new main spec `openspec/specs/<capability>/spec.md` starts with `# <capability> Specification`, keeps the delta's `## Purpose` verbatim, and lists requirements under `## Requirements`;
  - an existing main spec gets `ADDED`/`MODIFIED`/`REMOVED`/`RENAMED` requirements applied in place, keeping untouched requirements;
  - no delta headers (`## ADDED Requirements`, `# Spec Delta`, …) may remain.
- Moving each change without staging to `openspec/changes/archive/YYYY-MM-DD-<name>/`.
- A complete list of unstaged paths and the same JSON output as `implement-issue` (`prUrl: null`, no `Closes #` because there is no issue). The host runs no [repository commands](operations.md#archives) for archives. It opens the PR, waits for a human to merge it, and only then closes the Milestone.

### What `review-pr/SKILL.md` should cover

When a headless `reviewer` is configured, `dumb-factory` opens the PR as a Draft and runs the reviewer in the same worktree. The prompt includes the skill, the issue, the PR URL and the round number (`R/N`). Claude and Codex also receive a [host-verified review inventory](architecture.md#reviewer-interface--harness-adapters).

An ACP reviewer uses built-in review instructions and inspects the pinned checkout independently of the coder session. [ACP review setup](tool-setup.md#opt-in-antigravity-acp-review)

For headless review, Claude receives an `--allowedTools` list for read-only inspection, Codex uses the `read-only` sandbox and Antigravity uses sandboxed plan mode and receives evidence collected by the host, including the complete text diff, `AGENTS.md` and `openspec/config.yaml` when the repository tracks them, and the contents of referenced OpenSpec documents. Its prompt instructs it to use that evidence without calling tools. See the [reviewer adapters](architecture.md#reviewer-interface--harness-adapters) for the exact CLI flags and result formats.

A custom skill should cover:

- A strictly **read-only** boundary: never edit files, change git state (commit, checkout, stash, push, fetch), or run `gh`. Only reading files and `git diff`/`git log`/`git status`/`git show` are allowed; the host posts the comment, re-runs the coder for fixes, pushes, and promotes the PR.
- Read the full diff using the commands from the [pinned inventory](architecture.md#reviewer-interface--harness-adapters) when supplied. If the host supplies neither an inventory nor the diff, use `git diff origin/main...HEAD`. Inspect the repository rules, the documents referenced by the issue, tests, concurrency, edge cases and security.
- Verdict calibration to avoid wasted fix rounds: `request_changes` only for genuine bugs, spec or rule violations, security/race hazards, or missing tests; `approve` (with optional `suggestion` comments) for minor nits.
- Severity rules for rare and harmless cases, problems that main already has, documented behavior, and outcomes that always block, such as data loss.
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

`verdict` is `approve` or `request_changes`; `severity` is one of `critical`, `major`, `minor`, `suggestion` (only `suggestion` is allowed with `approve`). The host adds these values and this rule to every review prompt, so a skill or a `REVIEW.md` with another scale does not replace them. The host reads `nit` as `suggestion`.

### PR Milestone and Development links

`dumb-factory` pushes the coder's branch and opens the pull request from the host, and every PR it creates links both:

- **Development** — `Closes #<N>` in the PR body. It fills GitHub's Development sidebar, closes the issue on merge, and lets `dumb-factory` detect issues already claimed by open PRs. The skill asks the coder to put it in `prBody`; the host appends it if missing.
- **Milestone** — `gh pr create --milestone "<milestone-title>"` whenever the issue has a milestone. The host resolves the issue's milestone via `gh` and passes its title to `--milestone`; when the coder prompt carries a `**Milestone:** <title>` line, that same title is used.

---

## 2. Repository commands

Declare how to install dependencies and how to check a change in the [`repository` block](tool-setup.md#repository-commands) of the factory configuration, not in the repository. The host runs the setup commands in each new worktree and the checks before it publishes or pushes issue work. Add the files that these commands produce, such as `node_modules/` or `dist/`, to `.gitignore`. A command that leaves a file Git does not ignore stops the step. See [Files left by commands](operations.md#files-left-by-commands).

Keep the configuration outside the repository, or review it as code if it lives in the main checkout. See [Command source](operations.md#command-source).

---

## 3. OpenSpec Integration (Optional)

The default issue and review flow needs no OpenSpec. The factory uses OpenSpec only when you enable an archive: the `archive-milestone` skill moves the changes that a Milestone or Feature references. To use it, initialize [OpenSpec](https://github.com/Fission-AI/openspec) in project scope:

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
2. Link OpenSpec across all three GitHub layers so the coder has specific requirements:
   - **Milestone description**: list the OpenSpec change(s) included in the release (e.g. `OpenSpec: openspec/changes/<change-name>/`).
   - **Feature issue** (`OpenSpec Reference` field): link the change folder and capability specs.
   - **Task issue** (`OpenSpec Reference` field): link the exact spec requirement(s) and `tasks.md` item(s) implemented by that PR.

---

## 4. GitHub Issue Hierarchy, Templates, and Labels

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

### Model and effort labels

With [`coder_label_pairs`](tool-setup.md#coder-settings-per-issue) configured, a `model:<name>` or `effort:<level>` label on an issue selects the coder settings for that issue. Choose them while you split a Feature into tasks: a routine task can use a smaller model or less effort, and a complex task more. A label replaces only its own field, and the resulting pair must be listed in the configuration. Without `coder_label_pairs` the labels have no effect on the coder.

Create the labels once:

```sh
gh label create "model:haiku"   --repo "$REPO" --description "Coder model for this issue"
gh label create "model:opus"    --repo "$REPO" --description "Coder model for this issue"
gh label create "effort:low"    --repo "$REPO" --description "Coder effort for this issue"
gh label create "effort:medium" --repo "$REPO" --description "Coder effort for this issue"
```

Assign them when you create the tasks, or later before the ready label:

```sh
gh issue create --repo "$REPO" --title "Fix typo in the install guide" --label "type:task,model:haiku,effort:low" --body-file task-typo.md
gh issue create --repo "$REPO" --title "Rework the session cache" --label "type:task,model:opus" --body-file task-cache.md
gh issue edit 42 --repo "$REPO" --add-label "effort:medium"
```

The factory reads the labels when it assigns the issue. A change after that applies to the next assignment only. An invalid combination skips the issue with a warning until the labels are corrected.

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

## 5. Repository Rules & CI

1. Add an `AGENTS.md` at the repo root with safety rules (branch + PR only, never merge, never commit secrets) and the verification commands. Declare the same commands as [checks](tool-setup.md#repository-commands).
2. Add CI workflows (`.github/workflows/ci.yml`) that run the same verification commands on every pull request.
3. *(Optional)* Add milestone-triggered releases (`.github/workflows/release.yml` with `on: milestone: types: [closed]`) so closing a `release/X.Y.Z` milestone with `0` open issues verifies `main`, builds artifacts, tags `release/X.Y.Z`, and creates a GitHub Release automatically.
