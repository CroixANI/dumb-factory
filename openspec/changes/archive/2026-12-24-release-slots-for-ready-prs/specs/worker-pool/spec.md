# Spec Delta

## MODIFIED Requirements

### Requirement: Bounded concurrent execution and slot occupancy
The system SHALL run at most `slots` concurrent issue workers, including repairs. It SHALL retain the slot through merge or closure unless work fails, is escalated, or continuous mode with positive `max_open_issue_prs` completes a verified Ready handoff. A handoff SHALL release the slot only after monitoring accepts ownership and worktree cleanup succeeds.

#### Scenario: Parallel dispatch of independent issues
- **WHEN** `slots` is `2` and two unblocked, unclaimed issues (`#10` and `#11`) are open with sufficient capacity
- **THEN** the factory runs two coder processes concurrently in separate git worktrees

#### Scenario: Slot remains occupied while awaiting PR merge
- **WHEN** the setting is omitted or zero, or the factory runs with `--once` regardless of the setting
- **THEN** a worker waiting for merge retains its slot until merge or closure under the existing failure and escalation rules

#### Scenario: Blocked issue waits for dependency
- **WHEN** issue #10 has reached Ready and #11 has `Blocked by #10`
- **THEN** #11 remains blocked while #10 is open even after its slot is released

#### Scenario: Independent work starts before merge
- **WHEN** one slot and a limit of two are configured, the only PR completes handoff and another independent issue is eligible
- **THEN** the second issue can start in that slot while the first PR remains open

#### Scenario: Ready after explicit resume
- **WHEN** a running owner in the opt-in mode verifies Ready after resume, retires the checkpoint and completes cleanup
- **THEN** an accepted transfer SHALL free the slot and preserve the existing claim, registry ownership and run identity without counting the PR twice
- **AND** only the monitor records the eventual terminal result even if the slot has been reassigned

#### Scenario: Foreground resume
- **WHEN** foreground resume completes with a positive PR limit configured
- **THEN** it exits after verified Ready, checkpoint retirement and cleanup without starting a watcher

#### Scenario: Incomplete transfer
- **WHEN** a PR is still Draft or the watcher cannot accept ownership
- **THEN** the original worker retains responsibility under existing review, monitoring and escalation rules

## ADDED Requirements

### Requirement: Limit admission of new issue work
In continuous mode a positive `max_open_issue_prs` SHALL limit new starts using distinct open issue-linked PRs plus reservations for work without a counted PR. The factory SHALL reserve capacity before dispatch and defer new starts on incomplete discovery. A negative value SHALL fail configuration validation.

#### Scenario: Simultaneous starts near the limit
- **WHEN** two slots are free, the limit is three and a manual PR linked to two issues and a separate Draft are open
- **THEN** only one new issue can start and its published PR replaces its reservation exactly once

#### Scenario: Capacity exhausted
- **WHEN** the count meets or exceeds the limit, including after an external PR opens
- **THEN** new starts stop, monitoring and repairs continue, and capacity is rechecked after closure, merge or failed publication

#### Scenario: Missing claims page
- **WHEN** any page of open PR discovery fails
- **THEN** no new issue starts and existing watchers keep their claims

### Requirement: Report waiting work separately
The factory SHALL report waiting PRs separately from occupied slots in state and dashboard views and preserve run identity, elapsed waiting time and usage across handoffs.

#### Scenario: Slot reused
- **WHEN** issue #10 is waiting and its previous slot is coding #12
- **THEN** only #12 occupies that slot and #10 remains visible as waiting with its PR link until a subsequent transition
