# Spec Delta

## Purpose

Let operators run isolated Codex review and editing turns with verified results, bounded interruption and usage per attempt.

## ADDED Requirements

### Requirement: Independent transport selection
The factory SHALL accept `app-server` only for Codex. It SHALL select the coder and reviewer independently and keep `headless` as the default. It MUST NOT retry a failed invocation on another transport.

#### Scenario: Mixed roles
- **WHEN** a headless coder receives changes from an App Server reviewer
- **THEN** the fix uses the configured headless coder and the next review uses a fresh App Server attempt

#### Scenario: Coder scope
- **WHEN** the Codex coder selects App Server
- **THEN** implementation and ordinary review fixes, including authorized resumed fixes, use App Server
- **AND** a failed repository check on either path can trigger a fresh App Server attempt within the existing repair budget
- **AND** CI fixes, conflict repairs and archives retain their headless path from the outset

#### Scenario: Invalid selection
- **WHEN** a non-Codex role requests App Server at startup or resume
- **THEN** validation fails before dispatch

### Requirement: Isolated startup
The factory SHALL start a dedicated Codex App Server over stdio for one ephemeral thread and one turn per attempt. It SHALL verify the effective checkout, sandbox, model, effort, unattended policy and scoped MCP registration before sending the assignment.

#### Scenario: Independent attempts
- **WHEN** two slots run Codex or a reviewer follows a coder
- **THEN** each attempt sees only its own submission server and role tool and inherits no other thread, history or submission authority
- **AND** no persistent registration or interactive login occurs

#### Scenario: Unverified setup
- **WHEN** the CLI is incompatible, a requested setting differs, the sandbox permits broader access, or a required tool is missing or ambiguous
- **THEN** the host stops before the turn and reports the failed setup step without sending the prompt

### Requirement: Correlated turn completion
The host SHALL require one valid attempt-bound MCP submission, a successful matching tool completion and a successful matching terminal turn. It SHALL reject ambiguous execution even if a candidate exists and the process exits successfully.

#### Scenario: One verified result
- **WHEN** the assigned tool completes and the active turn completes successfully with no error
- **THEN** the host closes the result channel, completes cleanup and passes the validated candidate to the role's existing checks
- **AND** agent messages and progress events cannot supply or override the candidate

#### Scenario: Invalid result or failure after submission
- **WHEN** a submission is missing, invalid, repeated or stale, the tool fails, the turn fails or the stream ends before completion
- **THEN** no commit, approval or publication follows from the attempt

#### Scenario: Loss of protocol integrity
- **WHEN** a control frame is oversized or malformed, a response ID is unknown, or a result or terminal event belongs to another thread or turn
- **THEN** the host fails the attempt without accepting any later success

### Requirement: Bounded authority
The host SHALL enforce the role sandbox without granting elevation, network access to tools, extra write roots, interactive input or persistent permissions. It SHALL stop the attempt on an unauthorized request.

#### Scenario: Unexpected request
- **WHEN** Codex requests command approval, a permission grant, sign-in or a tool from another attempt
- **THEN** the host rejects the request, invalidates the candidate and shuts down without waiting for a person

#### Scenario: Host-managed edits
- **WHEN** an issue coder returns a successful `submit_result` for its assigned branch
- **THEN** only the host may stage, commit and publish after checking the registered worktree, repository, branch, expected head, unchanged index, null PR URL, exact file list and declared checks at their existing gates

#### Scenario: Fix authorization
- **WHEN** a fix starts after a review or an authorized resume
- **THEN** the host verifies the reviewed head, current PR and original review evidence before giving a fresh attempt edit authority
- **AND** stale evidence or an unexpected checkout stops the fix without dispatch

### Requirement: Cancellation and recovery
The host SHALL revoke result authority on cancellation, deadline or forced shutdown, interrupt the active turn when known and bound process cleanup. It SHALL preserve the existing admission, retry and manual recovery rules.

#### Scenario: First shutdown signal
- **WHEN** a drain begins during an admitted turn
- **THEN** the host allows the turn to finish within its deadline and delivers a verified result without starting another turn

#### Scenario: Interrupt races completion
- **WHEN** cancellation wins before acceptance and the server then reports success or ignores the interrupt
- **THEN** the attempt cannot succeed and the host terminates remaining children after a bounded grace period
- **AND** the slot cannot reuse the checkout until cleanup is verified

#### Scenario: Restart during a fix
- **WHEN** a process disappears after edits or submission
- **THEN** only verified durable delivery evidence permits a fresh attempt with the remaining budget
- **AND** uncertain edits stay available for manual recovery without an automatic commit or repeated push

### Requirement: Private progress and usage
The host SHALL report bounded tool activity and measured usage for the assigned attempt through the existing telemetry writer. It SHALL preserve unknown values, distinguish included token categories and count each attempt once, including failed attempts.

#### Scenario: Tool activity
- **WHEN** tool items start and finish out of order across concurrent slots
- **THEN** each run shows its own tool kind, state and outcome without raw frames, prompts, tool arguments, output or credentials

#### Scenario: Cumulative totals
- **WHEN** a fresh thread with a known zero baseline reports cumulative input of 40, 100 and 100 with 60 cached reads in the final total, then fails
- **THEN** the attempt contributes 100 input tokens including 60 cached reads once and leaves unreported cost unknown
- **AND** the host does not add the last-call counters or context size to the total

#### Scenario: Unreliable measurements
- **WHEN** a counter has no verified baseline, regresses or overflows
- **THEN** that metric is unknown for the attempt and independent valid counters remain usable
