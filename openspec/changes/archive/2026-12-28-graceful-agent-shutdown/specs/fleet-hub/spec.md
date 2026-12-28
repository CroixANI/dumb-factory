## MODIFIED Requirements

### Requirement: Factory state
The overview SHALL show each factory as `active`, `stopping`, `stopped` or `no signal`, each with a glyph and a word. A factory SHALL count as active only while its last heartbeat is at most 60 seconds old. A stopping factory SHALL count as active in totals and filters.

#### Scenario: Orderly stop
- **WHEN** a factory shuts down normally
- **THEN** the overview shows `stopped` and the time of the stop

#### Scenario: Agents finish before the stop
- **WHEN** a factory received its first shutdown signal and agents are still running
- **THEN** the overview shows `stopping` with the current slots and keeps the link to its live dashboard

#### Scenario: Crash
- **WHEN** a factory is killed and sends no heartbeat for more than 60 seconds
- **THEN** the overview shows `no signal`, the age of the last report and the slots as last known
