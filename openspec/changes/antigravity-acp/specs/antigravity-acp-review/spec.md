# Spec Delta

## Purpose

Allow read-only Antigravity review of large changes while preventing approval from incomplete or stale evidence.

## ADDED Requirements

### Requirement: Complete review evidence
The ACP reviewer SHALL cover every required evidence range for the verified revision within finite request, total size, part count and time budgets. The factory MUST preserve tracked rules, referenced specs, commit history, status and the complete text patch.

#### Scenario: Large text change
- **WHEN** a valid 1.25 MiB text patch with small shared instructions fits the ACP budgets
- **THEN** the host sends bounded requests including the final changed lines and verifies complete range coverage before accepting approval
- **AND** it bypasses the legacy single-prompt builder in both ordinary and resumed reviews

#### Scenario: Incomplete evidence
- **WHEN** collection fails, a patch is empty, binary or invalid, a required range is missing or any budget is exceeded
- **THEN** the PR stays Draft with an actionable diagnostic and no partial approval

### Requirement: One read-only review per revision
The factory SHALL require successful read-only sessions bound to the same base and head and one validated MCP review per session. It MUST NOT grant write permissions, change global settings or silently retry through print mode.

#### Scenario: Multiple parts in one round
- **WHEN** all parts complete and the cross-file synthesis approves but one part has a blocking finding
- **THEN** one review requests changes and preserves the finding with its original file and line
- **AND** the host counts one round regardless of session count

#### Scenario: Failed or stale session
- **WHEN** permissions cannot be constrained, a session fails or is interrupted, a submission is missing or the base or head changes
- **THEN** the host rejects that batch and cannot mark the PR Ready

#### Scenario: Provider pause
- **WHEN** a verified quota failure interrupts a review
- **THEN** continuous mode retains the logical round and rebuilds evidence after recovery with fresh attempt identities
- **AND** single-run mode fails without waiting
