# Spec Delta

## ADDED Requirements

### Requirement: Factory folder and day summary
`state.json` SHALL include the folder in which the factory runs and a summary of the current UTC day with its date, runs by outcome and cost with coverage. The fields SHALL be optional for readers, and the schema version SHALL stay unchanged.

#### Scenario: Idle factory at midnight UTC
- **WHEN** the UTC day changes while the factory is idle
- **THEN** the next heartbeat publishes a summary of the new day without runs

#### Scenario: Unknown cost
- **WHEN** no step of the day reports a cost
- **THEN** the summary marks the cost as unmeasured instead of zero

#### Scenario: Restart during the day
- **WHEN** the factory restarts
- **THEN** the summary includes the runs recorded earlier on the same UTC day

#### Scenario: Older reader
- **WHEN** an older factory reads the state file after losing the repository lock
- **THEN** it reports the owner's status as before
