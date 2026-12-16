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
