# Spec Delta

## ADDED Requirements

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
