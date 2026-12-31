## ADDED Requirements

### Requirement: Update factory branches behind main
While a factory PR waits for merge, the host SHALL update its branch from `main` if the branch is behind and `main` requires up-to-date branches through a ruleset or classic protection. It SHALL update only an open Ready PR from the same repository that targets `main`, has the expected factory head and carries neither `automation-stopped` nor `needs-human-review`. An update SHALL NOT start a coder or reviewer, occupy a worker slot of its own or use the conflict repair budget.

#### Scenario: Ready PR falls behind a strict main
- **WHEN** a comparison of the PR head with `main` shows missing commits and `main` requires up-to-date branches
- **THEN** the host requests a branch update that names the expected head

#### Scenario: Up-to-date branches not required
- **WHEN** neither a ruleset nor classic protection requires up-to-date branches
- **THEN** the host leaves the branch unchanged

#### Scenario: Rule cannot be read
- **WHEN** GitHub does not let the host read whether `main` requires up-to-date branches
- **THEN** the host leaves the branch unchanged and logs the cause once

#### Scenario: Ineligible PR
- **WHEN** the PR is a Draft, is held, or has an unexpected head, branch, base or source repository
- **THEN** the host does not request an update

#### Scenario: PR without a worker
- **WHEN** the PR released its worker slot or idle reconciliation tracks it, also after a restart
- **THEN** the same rules apply and the update uses no worker slot

#### Scenario: Unknown result
- **WHEN** a request fails without a clear answer or the new head has not appeared
- **THEN** the host reads the PR again before another request, limits repeated requests and does not escalate the PR

### Requirement: Verify ownership of an updated head
The host SHALL accept a new head after its own update request only if the commit merges a commit of `main` into the previous factory head and its tree equals the clean merge of these two commits. An accepted head SHALL be a factory head for CI recovery, conflict repair, change sizes and statistics.

#### Scenario: Update lands
- **WHEN** a later read shows a new head that passes verification
- **THEN** the host tracks it as the factory head and continues CI and conflict recovery on it

#### Scenario: Head changed or verification failed
- **WHEN** the head changed before the update, or the new head has other parents or other content
- **THEN** the host applies the existing handling of external changes

#### Scenario: Update conflicts
- **WHEN** GitHub cannot merge `main` into the branch
- **THEN** the branch stays unchanged and the PR remains eligible for conflict repair

#### Scenario: Verification interrupted
- **WHEN** the host cannot fetch or inspect the new head
- **THEN** it tries again without accepting the head or escalating an open PR
