## ADDED Requirements

### Requirement: Draining status
From the first shutdown signal until the workers stop, the writer SHALL publish the process status `draining` in `state.json` and in snapshots, with the slots that are still busy. Heartbeats SHALL continue during that time.

#### Scenario: Agent finishes during shutdown
- **WHEN** one of two running agents finishes after the first signal
- **THEN** its step keeps its own outcome, its slot becomes free after delivery and the other slot stays busy

#### Scenario: Work stopped by the shutdown
- **WHEN** a run ends because no further turn was admitted
- **THEN** its record distinguishes this from a failure and from a crash

#### Scenario: Second factory during a drain
- **WHEN** another factory starts for the same repository while the first one is draining
- **THEN** it reports the draining factory as the live owner and exits
