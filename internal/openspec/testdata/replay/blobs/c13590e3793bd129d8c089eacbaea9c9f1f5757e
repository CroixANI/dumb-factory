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

### Requirement: Verified host publication
The host SHALL verify a clean checkout, safe local branch, configured repository and push destination for issue, archive and fix runs.

#### Scenario: Invalid branch or remote
- **WHEN** the checkout is detached, dirty or protected, the supplied branch is a refspec, option or different branch, or origin identifies another repository
- **THEN** the host refuses publication before pushing

#### Scenario: Omitted branch
- **WHEN** a coder omits the branch on a valid checkout
- **THEN** the host uses the verified local branch consistently through publication and fixes

#### Scenario: Existing PR supplied by coder
- **WHEN** a coder reports a PR URL
- **THEN** the host requires an open PR in the configured repository with matching source repository, branch, SHA and main base, plus Draft state for automated review, before commenting, labeling, promoting or waiting

### Requirement: Complete claim and dependency discovery
The scheduler SHALL consider all pages of open issues, PRs and native blockers alongside textual dependencies before selecting the lowest eligible issue numbers.

#### Scenario: Later page contains a claim or blocker
- **WHEN** a later page identifies an open PR claim or an open blocker
- **THEN** the scheduler skips the affected issue even if the blocker was absent from the first issue page

#### Scenario: Relationship data unavailable
- **WHEN** a query fails transiently or returns incomplete data
- **THEN** the host warns and defers affected work, using text alone only for explicitly unsupported native relationships

### Requirement: Conflict-free publication and handoff
The host SHALL verify mergeability against the current base before publishing an issue or archive branch, sending it for review or promoting a Draft. A confirmed conflict SHALL return the work to the coder.

#### Scenario: Adjacent task completions collide
- **WHEN** parallel branches mark adjacent OpenSpec tasks complete and one merges first
- **THEN** the host withholds publication or handoff until the coder preserves both completions and verification passes

#### Scenario: Clean branch behind main
- **WHEN** main advances without a merge conflict
- **THEN** the host permits handoff without a repair cycle

### Requirement: Monitor and repair conflicts until merge
The host SHALL monitor open factory PRs during merge waiting and resume monitoring tracked Ready PRs after slot release without dispatching duplicate workers.

#### Scenario: Main advances after approval
- **WHEN** a monitored PR becomes conflicting
- **THEN** the host returns it to Draft, routes the conflict to the coder on the same branch, verifies the resolution and pushes without force, then repeats configured review on the new head before Ready

#### Scenario: Inconclusive check or terminal state
- **WHEN** mergeability is unknown or a query fails
- **THEN** the host retries with backoff without promoting or starting repair, and stops on closure, merge or cancellation

#### Scenario: Unsafe or repeated repair
- **WHEN** the head changes externally, ownership is uncertain, resolution requires human judgment or the repair budget is exhausted
- **THEN** the host stops automated writes to the branch and reports the need for human intervention without overwriting work

#### Scenario: Operational stop or manual hold
- **WHEN** a conflict repair stops because it is unsafe or exhausted
- **THEN** the host reports the cause and attempts to add `automation-stopped` without assigning a risk label
- **AND** both active monitors and idle reconciliation respect either `automation-stopped` or `needs-human-review` without removing either label

### Requirement: Verify candidates before dispatch
The coordinator SHALL verify that each selected issue is open before dispatch. After a worker observes a merge, the same process SHALL require a new reopen event before dispatching that issue again.

#### Scenario: Closure lags behind merge
- **WHEN** a merged issue still appears open and its reopen count has not increased since dispatch
- **THEN** the coordinator skips it and continues filling free slots from other candidates

#### Scenario: Stale or unverifiable candidate
- **WHEN** the current state is closed or the state or reopen count cannot be verified
- **THEN** the coordinator defers that candidate without starting a coder or blocking other eligible issues

#### Scenario: Reopened between polls
- **WHEN** the issue is open with a higher reopen count after a merge
- **THEN** it is eligible again subject to the normal label, blocker and claim checks
