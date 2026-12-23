# antigravity-acp-coder Specification

## Purpose

Define the authority and lifetime of an opt-in Antigravity coder session.

## Requirements

### Requirement: Independent coder selection
The factory SHALL accept ACP coding only for Antigravity, preserve default headless behavior and select reviewer transport independently.

#### Scenario: Mixed roles
- **WHEN** an agy coder selects acp and the reviewer selects headless
- **THEN** issue coding uses ACP and review uses its own headless process without access to coder tools

#### Scenario: Compatibility
- **WHEN** the coder uses legacy configuration, omits transport or runs an archive job
- **THEN** the existing headless path remains in use

#### Scenario: Unsupported selection
- **WHEN** a different coder provider requests ACP
- **THEN** configuration fails before dispatch

### Requirement: Scoped edit turn
The host SHALL verify sandbox settings and checkout identity, restrict permissions to the active turn and require exactly one valid submit_result and successful turn completion before accepting edits.

#### Scenario: Verified edits
- **WHEN** the active coder submits one valid edit result and ends normally
- **THEN** the host revokes turn authority, verifies Git state and owns commit and publication

#### Scenario: Untrusted request
- **WHEN** a permission targets another session, an escaped path, Git metadata or an arbitrary command
- **THEN** the host denies it and prevents publication of the failed turn

#### Scenario: Ambiguous result
- **WHEN** a submission is stale, invalid, duplicated or missing, or the turn fails after submission
- **THEN** the host rejects the turn and retains unverified work for recovery

### Requirement: Verified continuation
Delivery SHALL reuse a healthy session only for the same issue and verified checkout with unchanged settings, keeping the reviewer isolated and the coder idle between turns.

#### Scenario: Review requests changes
- **WHEN** the verified review comment and current head authorize a fix and the session still matches
- **THEN** the same session receives a fresh turn with new result authority and the existing round budget

#### Scenario: Changed identity
- **WHEN** the branch, worktree, head or settings no longer match
- **THEN** the session closes without receiving another assignment and delivery revalidates before proceeding

### Requirement: Bounded recovery
The factory SHALL terminate the coder before releasing its worktree, preserve existing recovery and quota gates and record sanitized attempt outcomes.

#### Scenario: Cancellation or provider pause
- **WHEN** cancellation, timeout or quota interrupts a turn
- **THEN** the host invalidates its result channel, bounds shutdown, reaps the child and respects provider admission before retry

#### Scenario: Restart during a fix
- **WHEN** the live session is lost
- **THEN** a fresh session may continue only from verified durable evidence without duplicating effects or resetting budgets, and uncertain state requires manual handling
