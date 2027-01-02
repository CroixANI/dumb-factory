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

#### Scenario: Escalation names the cause
- **WHEN** a conflict repair stops
- **THEN** the host SHALL report an outside change only for a changed PR, remote branch or checkout that the repair did not cause
- **AND** it SHALL report rejected coder edits, a local checkout that was not ready, a changed local merge state, a resolution that failed verification, an unsupported conflict and diverged local and PR branches as separate causes
- **AND** a stored review escalation SHALL carry the same reason and require a human handoff for each of these causes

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

### Requirement: Preserve claims during Ready handoff
In the opt-in continuous mode the factory SHALL transfer only a verified open Ready issue PR to one background monitor. It SHALL retain the issue claim across handoff, monitoring and repair. It SHALL apply the original dispatch reopen count to merge suppression and retain existing failure cooldowns on closure without merge.

#### Scenario: Ready with or without automated review
- **WHEN** configured review has approved the current head or no reviewer is configured, and the expected repository, main base, branch, head, Ready status and absence of holds are confirmed
- **THEN** a monitor can take ownership without marking the issue merged or completing its run

#### Scenario: Stale listing and delayed issue closure
- **WHEN** a listing omits a monitored PR or its issue still appears open after observed merge
- **THEN** the local claim prevents duplicate work before merge and a verified new reopen is required after merge

#### Scenario: Closure without merge
- **WHEN** the monitor confirms closure without merge
- **THEN** the run fails once, the reservation is released and normal issue cooldown and eligibility checks apply

### Requirement: Admit repairs through the worker pool
Background monitoring SHALL use existing backoff and exclusive ownership. Its only write SHALL be the update of a branch behind `main`. A confirmed conflict or eligible failed GitHub Actions check SHALL enqueue at most one repair per PR, with priority over new issues at the next available slot and subject to provider admission. Repair SHALL retain the existing budget and publication safeguards.

#### Scenario: Conflict while all slots are busy
- **WHEN** repeated polls confirm the same conflict at the PR limit
- **THEN** one repair waits without a worktree and can use the next available slot without a new PR reservation

#### Scenario: Failed CI after slot reuse
- **WHEN** a monitored PR has a failed check while its former slot is busy
- **THEN** the watcher SHALL queue recovery without writing to GitHub or starting a coder
- **AND** the worker SHALL revalidate ownership, approval, holds, checkout, head and failed run attempt before acting

#### Scenario: Conflict and CI failure overlap
- **WHEN** both signals apply to one PR
- **THEN** a single worker SHALL resolve the conflict first and discard stale CI evidence after a head change

#### Scenario: CI recovery across restart
- **WHEN** a watcher rediscovers a failed run after a push or restart
- **THEN** recovery SHALL preserve reserved attempts, avoid duplicate reruns and enforce three attempts per PR across coder calls and reruns independently of conflict and review budgets
- **AND** a [check repair](../repo-onboarding-init/spec.md) after a CI fix SHALL belong to the attempt that produced the fix and SHALL NOT use another one

#### Scenario: Head or hold changes before repair
- **WHEN** a queued repair encounters an external head, uncertain ownership, a hold or exhausted budget
- **THEN** the host applies existing stop and escalation rules without changing the branch or removing holds

#### Scenario: Repair returns to monitoring
- **WHEN** an authorized repair pushes a verified resolution on the same branch
- **THEN** configured review repeats on the new head before Ready and only one monitor resumes with the remaining budget

#### Scenario: GitHub reads lag behind a repair push
- **WHEN** the PR snapshot or the listing of open PRs still shows the previous head right after the push of a repair, while the other read shows the pushed head
- **THEN** the host SHALL repeat the reads within one fixed count and time that also cover failed reads, and either shutdown signal SHALL end the wait
- **AND** a head that is neither the previous nor the pushed head SHALL stop every push, review and Ready transition without a retry, and SHALL allow only the handoff comment and the `automation-stopped` label

#### Scenario: Stop after a repair returned the PR to Draft
- **WHEN** the host pushed a repair, returned the PR to Draft and cannot confirm that it may continue, reaches a provider usage limit under `--once`, or stops on the first shutdown signal without saved state for `resume`
- **THEN** it SHALL post the reason and attempt to add `automation-stopped`, also if someone else moved the head before the comment
- **AND** it SHALL NOT add the label if the head moved again after the check before the comment
- **AND** it SHALL repeat a failed read before the comment or the label within a fixed count and time, in every worker that made the repair
- **AND** one listing of open PRs SHALL confirm the claim if it shows the previous or the pushed head
- **AND** it SHALL write nothing to a PR that is closed, merged, held or no longer a Draft, or to a PR that has a background monitor and no verified claim on its issue

#### Scenario: Repaired PR unreadable after its approval was posted
- **WHEN** the host returned the PR to Draft for a repair, posted the approval of the repaired head, and the bounded reads before Ready all fail
- **THEN** it SHALL leave the PR unchanged, without a handoff comment or the `automation-stopped` label
- **AND** it SHALL keep the approval in a local review record and report locally that the reviewed commit was not verified

#### Scenario: Cancellation and restart
- **WHEN** shutdown occurs with waiting or queued work
- **THEN** monitors stop, pending work starts no new coder and active workers drain before repository ownership is released
- **AND** restart rebuilds claims from complete open PR discovery before new dispatch and resumes automation only for verified eligible factory PRs

### Requirement: Update factory branches behind main
While a factory PR waits for merge, the host SHALL update its branch from `main` if the branch is behind and `main` requires up-to-date branches through a ruleset or classic protection. It SHALL update only an open Ready PR from the same repository that targets `main`, has the expected factory head and carries neither `automation-stopped` nor `needs-human-review`. An update SHALL NOT start a coder or reviewer, occupy a worker slot of its own or use the conflict repair budget.

#### Scenario: Ready PR falls behind a strict main
- **WHEN** a comparison of the PR head with `main` shows missing commits and `main` requires up-to-date branches
- **THEN** the host requests a branch update that names the expected head

#### Scenario: Up-to-date branches not required
- **WHEN** neither a ruleset nor classic protection requires up-to-date branches, or the strict ruleset has no required status check and therefore no effect
- **THEN** the host leaves the branch unchanged

#### Scenario: Rule cannot be read
- **WHEN** GitHub does not let the host read whether `main` requires up-to-date branches
- **THEN** the host leaves the branch unchanged and logs the cause once

#### Scenario: Ineligible PR
- **WHEN** the PR is a Draft, is held, or has an unexpected head, branch, base or source repository
- **THEN** the host does not request an update

#### Scenario: PR loses its issue claim
- **WHEN** another open PR claims the issue of a PR that was resumed, released its slot or is tracked by idle reconciliation, or the claim cannot be verified against a fresh PR read right before the request
- **THEN** the host does not request an update

#### Scenario: PR without a worker
- **WHEN** the PR released its worker slot or idle reconciliation tracks it, also after a restart
- **THEN** the same rules apply and the update uses no worker slot

#### Scenario: Repair requested during an update
- **WHEN** CI fails or a conflict appears while a requested update can still land
- **THEN** the host defers the repair until the new head is accepted or the update can no longer land

#### Scenario: Unknown result
- **WHEN** a request fails without a clear answer or the new head has not appeared
- **THEN** the host reads the PR again before another request, limits repeated requests and does not escalate the PR

### Requirement: Verify ownership of an updated head
The host SHALL accept a new head after its own update request only if the commit merges a commit of `main` into the previous factory head and its tree equals the clean merge of these two. GitHub SHALL also report its own valid signature, the requesting account as the author, and a commit date in the interval of a request that was accepted or whose result is unknown. An accepted head SHALL be a factory head for repairs and statistics.

#### Scenario: Update lands
- **WHEN** a later read shows a new head that passes verification
- **THEN** the host tracks it as the factory head and continues CI and conflict recovery, change sizes and statistics on it

#### Scenario: Head changed or verification failed
- **WHEN** the head changed before the update, or the new head has other parents or other content
- **THEN** the host applies the existing handling of external changes

#### Scenario: Manual update after failed requests
- **WHEN** a person updates the branch by hand and every factory request was rejected, was never sent or ended long before
- **THEN** the host treats the new head as an external change

#### Scenario: Local merge with a matching author and date
- **WHEN** the result of a request is unknown and a person pushes a clean local merge with the author email of the host account and a commit date in the interval of the request
- **THEN** the host treats the new head as an external change

#### Scenario: Active account changed after the request
- **WHEN** the active `gh` account changes while a request is pending
- **THEN** the host uses the account that it recorded before the request: it accepts an update by that account, treats an update by any other account as an external change, and sends no request from the new account until the pending one can no longer land

#### Scenario: Restart with a pending update
- **WHEN** a request was sent before a restart and its head appears after the restarted host first read the PR
- **THEN** the host treats the new head as an external change

#### Scenario: Update conflicts
- **WHEN** GitHub cannot merge `main` into the branch
- **THEN** the branch stays unchanged and the PR remains eligible for conflict repair

#### Scenario: Verification interrupted
- **WHEN** the host cannot fetch or inspect the new head, or GitHub cannot check its signature at the moment
- **THEN** it tries again without accepting the head or escalating an open PR

#### Scenario: Local files block the updated head
- **WHEN** the worktree holds uncommitted work, including ignored files if no repository command is declared
- **THEN** the host keeps the files and the local head and does not start a repair
