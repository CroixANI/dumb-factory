## ADDED Requirements

### Requirement: Live dashboard reconnection
The live page and status API SHALL identify the server instance, repository and snapshot version. The page SHALL refresh when any of these changes and bound each poll to ten seconds including response bodies.

#### Scenario: Restart with a repeated version
- **WHEN** a new instance serves the same repository and version at the same address
- **THEN** the open tab loads the new snapshot and records its instance ID

#### Scenario: Address reused for another repository
- **WHEN** a different repository takes over the address
- **THEN** the tab title, visible heading and dashboard data all show the repository from the new page

#### Scenario: Stalled response
- **WHEN** either request stalls before headers or while reading JSON or HTML
- **THEN** the page aborts the poll, marks the connection unavailable and retains the previous snapshot
- **AND** polling resumes automatically and a successful poll restores the connected status
