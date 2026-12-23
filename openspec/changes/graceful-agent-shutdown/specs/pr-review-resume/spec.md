## ADDED Requirements

### Requirement: Interrupted standalone resume
The owner SHALL preserve pending review state through shutdown and require explicit resume for further review actions.

#### Scenario: Shutdown before successful completion
- **WHEN** a standalone resume drains with pending work before verified Ready, checkpoint retirement and cleanup
- **THEN** it reports paused-by-shutdown and exits 1
- **AND** restart restores the claim without continuing review until an explicit request passes all existing checks
