## MODIFIED Requirements

### Requirement: Bounded provider streams and isolated transcripts
The runner SHALL process coder and reviewer streams incrementally with bounded memory and reserve a unique private transcript per invocation.

#### Scenario: Simultaneous invocations
- **WHEN** two repositories start the same issue number and round in the same second under a shared log directory
- **THEN** their transcript paths differ and neither invocation truncates the other's output

#### Scenario: Provider-specific terminal data
- **WHEN** a headless Claude, agy or Codex invocation emits progress before completing
- **THEN** Claude uses its last terminal `type=result` envelope, agy uses the nested payload of `event=result` with success and denied-action checks, and Codex uses its final output file
- **AND** progress alone, a failed process or an invalid final payload cannot authorize publication or approval

#### Scenario: Usage across several Claude results
- **WHEN** one Claude invocation returns several terminal results
- **THEN** the runner SHALL sum tokens, turns and duration, which Claude reports per turn, and SHALL take the cost from the last nonzero running total
- **AND** a token or turn counter missing from any of these results, or a cost missing from the last one, stays unknown

#### Scenario: Large streams and log failures
- **WHEN** a stream exceeds the parser buffer or the transcript sink fails
- **THEN** the runner keeps draining output with bounded memory, warns on storage failure and preserves cancellation
- **AND** an oversized progress record cannot hide a valid later result, while an oversized terminal payload fails validation
- **AND** healthy transcripts preserve raw output including skipped records

#### Scenario: ACP review attempts
- **WHEN** ACP completes, fails or retries a review
- **THEN** history distinguishes transport, version, skill digest, model, effort, logical round, attempt, session, turn, prompt bytes, tool outcomes, permission decisions, elapsed time and failure phase when available
- **AND** the writer counts reported usage once per attempt, keeps unknown values distinct from zero and never treats context occupancy as token spend
- **AND** neither progress nor end_turn alone authorizes approval
