# Spec Delta

## ADDED Requirements

### Requirement: Complete child discovery before closure
The host SHALL combine checklist references, all pages of repository issues and all supported native sub-issue pages before closing a Feature.

#### Scenario: Incomplete child set
- **WHEN** a later page contains an open child or a supported relationship query fails
- **THEN** the Feature stays open and the host warns on query failure

#### Scenario: Unsupported sub-issues
- **WHEN** native sub-issues are explicitly unsupported
- **THEN** complete textual discovery remains sufficient if at least one child exists and all children are confirmed closed
