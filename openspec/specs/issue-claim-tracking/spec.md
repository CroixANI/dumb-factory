# issue-claim-tracking Specification

## Purpose

Defines duplicate-work prevention across concurrent slots and process restarts via open-PR detection, along with Milestone propagation to the coder prompt and PR/worktree conventions in the workflow skill.

## Requirements

### Requirement: In-memory and open-PR claim detection
The system SHALL avoid selecting any open issue that is already actively claimed by a running slot or already linked to an open pull request on GitHub.

#### Scenario: Issue already claimed by another slot in the same process
- **WHEN** slot `1` has claimed issue `#10` and slot `2` polls for the next workable issue
- **THEN** issue `#10` is excluded from candidate selection and slot `2` picks the next eligible issue (if any)

#### Scenario: Issue already has an open PR linked via GitHub Development
- **WHEN** `dumb-factory` restarts while an open PR exists whose `closingIssuesReferences` includes `#10`
- **THEN** `dumb-factory` logs that `#10` already has an open PR and skips selecting `#10`

#### Scenario: Issue already has an open PR linked via body text or branch name
- **WHEN** an open PR's body contains `Closes #10`, `Fixes #10`, or `Resolves #10` (case-insensitive) OR its head branch name contains `issue-10` (bounded by non-digits)
- **THEN** `dumb-factory` treats `#10` as already having an open PR and skips selecting `#10`

#### Scenario: Open PR list fetch error degrades safely
- **WHEN** fetching open PRs via `gh pr list` fails transiently
- **THEN** the error is logged and the poll cycle backs off rather than risking duplicate concurrent PR creation

### Requirement: Issue Milestone propagation to coder prompt
The system SHALL fetch each issue's Milestone title from GitHub and include it in the prompt passed to the coder when present.

#### Scenario: Issue assigned to a Milestone
- **WHEN** a picked issue belongs to Milestone `release/0.0.2`
- **THEN** the generated prompt includes a `**Milestone:** release/0.0.2` line alongside the issue number, title, and body

#### Scenario: Issue without a Milestone
- **WHEN** a picked issue has no Milestone assigned
- **THEN** the generated prompt omits the Milestone line and proceeds normally

### Requirement: Worktree-safe and PR-linking workflow skill
The repository workflow skill (`.agents/skills/implement-issue/SKILL.md`) SHALL instruct the coder to branch safely inside a detached git worktree and to link both the Milestone and closing issue when creating a pull request.

#### Scenario: Branching inside a detached worktree
- **WHEN** the coder runs inside a worktree prepared by `dumb-factory`
- **THEN** the skill instructs the coder not to run `git checkout main` (which fails when `main` is checked out in the primary repo) and instead to branch directly from `origin/main` (e.g. `git checkout -b feat/issue-<N>-<slug> origin/main`)

#### Scenario: Linking Milestone and Development issue on PR creation
- **WHEN** the coder opens a pull request via `gh pr create`
- **THEN** the skill instructs the coder to include `Closes #<N>` in the PR body (populating GitHub's Development sidebar and auto-closing the issue on merge) and to pass `--milestone "<milestone-title>"` whenever the issue specifies a Milestone
