# Spec Delta

## Purpose

Allow Antigravity to inspect a large local PR directly while preventing approval from incomplete or stale evidence.

## ADDED Requirements

### Requirement: On-demand local inspection
The factory SHALL give one read-only ACP session a bounded assignment for a verified checkout and revision per attempt. It MUST NOT embed the full patch or fan out review by patch size.

#### Scenario: Large text change
- **WHEN** a valid PR exceeds the 1 MiB headless input budget during ordinary review or resume
- **THEN** the reviewer can inspect local Git changes and files on demand, including changed lines beyond the first MiB and related code
- **AND** the factory bypasses the legacy prompt builder and records completed inspection separately from attempted calls

#### Scenario: Unverified coverage
- **WHEN** required instructions or changed ranges are skipped, sampled, unavailable or truncated
- **THEN** the host cannot promote the Draft based on approval and reports incomplete inspection
- **AND** it may retain validated change requests for correction

### Requirement: Scoped read-only decisions
The adapter SHALL enforce read-only workspace access and restrict tool permissions to verified inspection operations and the attempt's submission. It MUST NOT rely solely on permission callbacks or grant persistent access.

#### Scenario: Independent tool decisions
- **WHEN** concurrent requests include a valid pinned diff and an unrelated write or external read
- **THEN** the host correlates decisions by request ID, permits only authorized operations once and fails the attempt on denial
- **AND** if read-only isolation cannot be verified before dispatch, the adapter refuses to start the review

### Requirement: One verified verdict
The factory SHALL require successful completion, unchanged base and head and one valid MCP submission for the attempt. It MUST NOT silently retry through print mode.

#### Scenario: Findings across files
- **WHEN** the reviewer submits two blocking findings and completes successfully
- **THEN** the host preserves file and line information in one request for changes and counts one review round

#### Scenario: Missing or stale result
- **WHEN** end_turn arrives without a valid submission, a tool is denied, the session fails, the checkout changes or either revision moves
- **THEN** the host rejects the attempt and keeps the PR in Draft

#### Scenario: Provider pause
- **WHEN** a verified quota failure interrupts a review
- **THEN** continuous mode retains the logical round and rechecks the revision with a fresh attempt and session after recovery
- **AND** single-run mode fails without waiting
