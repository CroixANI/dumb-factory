## ADDED Requirements

### Requirement: Shutdown progress and outcomes
The writer SHALL distinguish draining, preserved pending work and forced interruption while retaining individual step outcomes.

#### Scenario: Agent succeeds during drain
- **WHEN** an outstanding turn finishes successfully with delivery still pending
- **THEN** the live draining view removes that outstanding role after handoff and records a successful step in a paused run
- **AND** recovery preserves a persisted paused summary and marks unfinished running records interrupted without discarding independent recovery data
