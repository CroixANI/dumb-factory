## ADDED Requirements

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

## MODIFIED Requirements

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

#### Scenario: Cancellation and restart
- **WHEN** shutdown occurs with waiting or queued work
- **THEN** monitors stop, pending work starts no new coder and active workers drain before repository ownership is released
- **AND** restart rebuilds claims from complete open PR discovery before new dispatch and resumes automation only for verified eligible factory PRs
