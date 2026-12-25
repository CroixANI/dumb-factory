## MODIFIED Requirements

### Requirement: Claude and Antigravity streamed coder results
For Claude and Antigravity invocations that return their structured payload on stdout, the host SHALL select the payload from the result record when stream events are present. Intermediate records supply progress.

#### Scenario: Stream result validation and usage
- **WHEN** the host processes a Claude or Antigravity stream carrying the coder result
- **THEN** it requires a `type=result` envelope from Claude or one terminal `event=result` with a successful nested `result` and no denied actions from Antigravity
- **AND** missing or invalid results, and repeated results other than Claude follow-up turns, fail the run. The host reads token usage, turn count and cost from these results when reported and leaves missing metrics unknown

#### Scenario: Claude follow-up turns
- **WHEN** a Claude stream for any role contains several `type=result` records because background work started further turns
- **THEN** the host SHALL act only on the last result, and an earlier valid result SHALL NOT replace a last result that is an error or lacks a valid structured output
- **AND** the host SHALL fail the run when Claude starts another main turn after the last result without returning a new one
- **AND** the host SHALL log the number of results without their content

#### Scenario: Unexplained repeated Claude results
- **WHEN** a further successful result has no origin, comes from a new user prompt or belongs to another session
- **THEN** the host SHALL reject the stream as contradictory even if a valid follow-up result comes later

#### Scenario: Legacy output compatibility
- **WHEN** a Claude or inline Antigravity invocation returns a legacy single JSON payload without stream events
- **THEN** the host may parse it as a bounded legacy result
