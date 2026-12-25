## MODIFIED Requirements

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
