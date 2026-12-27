# Spec Delta

## ADDED Requirements

### Requirement: Stored dashboard snapshot
The factory SHALL atomically store the data of its offline dashboard as versioned JSON next to the report, privately and at the same moments. A dashboard rendered from the stored data SHALL match the report of the same moment.

#### Scenario: Stopped factory
- **WHEN** the factory has stopped
- **THEN** another process can render its last dashboard without reading run records

#### Scenario: Heartbeat only
- **WHEN** only the heartbeat advances
- **THEN** the stored snapshot is not rewritten

#### Scenario: Storage failure
- **WHEN** the snapshot cannot be written
- **THEN** the factory logs one warning per failure streak and continues its work
