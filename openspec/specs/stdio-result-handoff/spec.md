# stdio-result-handoff Specification

## Purpose

Return one typed outcome from a role-specific harness invocation while keeping the result independent of progress output.

## Design rationale

Validate the role-specific result before decoding it into a map. A map can silently replace an earlier value when a key repeats, hiding contradictory instructions. Progress events can arrive before failure or cancellation and cannot establish the final outcome.

## Requirements

### Requirement: Protocol-only child mode
The binary SHALL serve bounded newline-delimited JSON-RPC on stdio for `dumb-factory mcp --issue <N>`. It MUST keep diagnostics on stderr and avoid poller setup, locks, GitHub and network listeners.

#### Scenario: Discovery and negotiation
- **WHEN** a client uses 2026-07-28 discovery or a valid inline request, or completes legacy 2025-11-25 initialization
- **THEN** the server exposes only the assigned submission tool and schema, preserves request IDs and sends no replies to notifications

#### Scenario: Invalid traffic
- **WHEN** the context is invalid, an unsupported request arrives, a frame exceeds 1 MiB or a notification tries to submit
- **THEN** no result is written, stdout remains protocol-only and termination leaves no listener

### Requirement: Single typed submission
The child SHALL publish at most one valid result per host-assigned attempt. The host MUST require a clean execution and revalidate the role and identity before consuming the outcome.

#### Scenario: Reviewer
- **WHEN** the reviewer calls submit_review with a valid verdict, summary and comments with severity critical, major, minor or suggestion, or with nit, which the host reads as suggestion
- **THEN** the child acknowledges the atomic publication bound to this repository, issue, run, attempt, round and revision
- **AND** submit_result is unavailable and duplicate submissions cannot replace the original

#### Scenario: Invalid arguments
- **WHEN** arguments are malformed, incomplete, contain an unknown severity or include host metadata
- **THEN** the tool rejects them without consuming the first valid submission

#### Scenario: Incomplete execution
- **WHEN** the terminal state fails, permission is denied, the result is absent, invalid or stale, or cleanup fails
- **THEN** no publication or approval follows, even with plausible console output
- **AND** verified quota failures take precedence over a missing submission and follow existing pause policy

### Requirement: Ephemeral MCP configuration
The host SHALL scope the server registration to the attempt without modifying global settings, starting authentication or widening permissions.

#### Scenario: Unavailable tool
- **WHEN** an adapter cannot discover or call its assigned tool unattended
- **THEN** it reports the failure and never silently falls back to another transport
