## MODIFIED Requirements

### Requirement: Claude and Antigravity streamed coder results
For Claude and Antigravity invocations that return their structured payload on stdout, the host SHALL select the payload from the result record when stream events are present. Intermediate records supply progress.

#### Scenario: Stream result validation and usage
- **WHEN** the host processes a Claude or Antigravity stream carrying the coder result
- **THEN** it requires a `type=result` envelope from Claude or one terminal `event=result` with a successful nested `result` and no denied actions from Antigravity
- **AND** missing or invalid results, and repeated results other than Claude follow-up turns, fail the run. The host reads token usage, turn count and cost from these results when reported and leaves missing metrics unknown

#### Scenario: Claude follow-up turns
- **WHEN** a Claude stream for any role contains several `type=result` records because background work started further turns
- **THEN** the host SHALL act only on the last result, and an earlier valid result SHALL NOT replace a last result that lacks a valid structured output
- **AND** the host SHALL fail the run when Claude starts another main turn after the last result without returning a new one
- **AND** the host SHALL log how many results there were and whether the last one was accepted, without their content

#### Scenario: One of several Claude results failed
- **WHEN** any result in the stream is an error, even if a later result is successful
- **THEN** the host SHALL fail the run with the latest failed result
- **AND** the only exception is a quota failure, which SHALL pause the provider and retry the step as for a single result

#### Scenario: Origin of further Claude results
- **WHEN** a stream contains a further result
- **THEN** the host SHALL accept its origin only if it is `task-notification` without a `subkind`, `auto-continuation`, or `peer` with a `senderTaskId` and neither `fromSession` nor `verifiedPeerPid`, which identifies a subagent of the same session
- **AND** any other, unknown, unreadable or missing origin SHALL make the stream contradictory
- **AND** the first result SHALL have no origin or the origin `human`

#### Scenario: Identity and order of Claude results
- **WHEN** a further result lacks a `session_id` or differs from the first one, or a present `result_index` does not equal the position of its result counted from zero
- **THEN** the host SHALL reject the stream as contradictory even if a valid follow-up result comes later

#### Scenario: Legacy output compatibility
- **WHEN** a Claude or inline Antigravity invocation returns a legacy single JSON payload without stream events
- **THEN** the host may parse it as a bounded legacy result

## ADDED Requirements

### Requirement: Claude sessions refuse outside messages
The host SHALL start every headless Claude role with `--settings '{"crossSessionInbound":"refuse"}'`, so that other sessions cannot add instructions to a running turn.

#### Scenario: Another session sends a message
- **WHEN** another Claude session on the machine messages a running coder or reviewer
- **THEN** Claude Code drops the message before the model sees it
- **AND** if a managed setting overrides this value, the host still rejects results of turns started by that message
