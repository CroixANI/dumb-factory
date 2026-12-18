# Spec Delta

## Purpose

Define local JSON workflows with typed agent results, deterministic host routing and explicit human decisions.

## ADDED Requirements

### Requirement: Explicit blueprint selection and validation
The factory SHALL run its default workflow without a configured blueprint and SHALL validate a selected versioned graph before claiming tasks or launching agents.

#### Scenario: Existing configuration
- **WHEN** the configuration omits `blueprint_path`
- **THEN** the factory uses its existing workflow without creating or downloading a definition

#### Scenario: Invalid graph
- **WHEN** the selected file is missing, malformed, contains duplicate or unknown keys, uses an unsupported version, references an unknown target or has no reachable end or finite positive budget
- **THEN** startup fails with a diagnostic identifying the invalid input before dispatch

### Requirement: Typed agent stages
The factory SHALL resolve each agent stage's worker, skill, inputs and built-in output contract and validate the harness result locally before routing.

#### Scenario: Same worker across multiple stages
- **WHEN** two stages use the same named worker and only one overrides its model or effort
- **THEN** only that stage uses the override and each stage receives its own resolved prompt and contract

#### Scenario: Invalid review or missing inputs
- **WHEN** an input is unavailable or the reviewer returns malformed data, missing fields or an unknown verdict
- **THEN** the factory reports the failure and withholds promotion and downstream actions

### Requirement: Deterministic bounded transitions
The Go host SHALL follow unconditional targets or a unique typed match against validated results and SHALL enforce finite stage, review and repair limits.

#### Scenario: Review requests changes
- **WHEN** the verdict is `request_changes` and the summary says to approve
- **THEN** the host follows the changes route with validated findings regardless of the prose

#### Scenario: Ambiguous or exhausted routing
- **WHEN** no route matches, multiple routes match or the next stage would exceed a limit
- **THEN** the host stops the graph, reports the reason and uses the existing failure or human escalation path

### Requirement: Protected host actions and human gates
The host SHALL limit actions to approved operations, enforce existing PR safeguards and keep final merge authority with the human.

#### Scenario: Attempt to bypass approval
- **WHEN** an agent requests a merge or a graph attempts Ready with a stale approval or conflicting head
- **THEN** the factory never merges and withholds Ready pending the existing repair, review or escalation process

#### Scenario: Waiting for a human
- **WHEN** a merge gate is active
- **THEN** the slot waits for the identified PR, records merge or closure distinctly and honors cancellation without reporting a false merge

#### Scenario: Observing a repeated stage
- **WHEN** a fix routes execution back to review
- **THEN** the new attempt retains the blueprint and stage identifiers and records its own worker, attempt number and outcome
