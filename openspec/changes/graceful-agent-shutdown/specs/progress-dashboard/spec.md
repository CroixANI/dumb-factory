## ADDED Requirements

### Requirement: Stopping factory
The live dashboard SHALL stay available while the factory drains. It SHALL show with a word that the factory is stopping, since when, and which slots are still working.

#### Scenario: Two agents are still running
- **WHEN** the first signal arrives while two of three slots are working
- **THEN** the page shows the stopping state with its start time and the two working slots without a manual reload

#### Scenario: Drain ends
- **WHEN** the last worker stops
- **THEN** the offline report shows the stopped factory and the outcome of each finished step
