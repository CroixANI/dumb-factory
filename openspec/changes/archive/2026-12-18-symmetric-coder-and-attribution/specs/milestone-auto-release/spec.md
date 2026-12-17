# Spec Delta

## ADDED Requirements

### Requirement: Fresh release eligibility
The host SHALL enumerate all release milestones and relevant issue pages and recheck eligibility immediately before closure.

#### Scenario: State changes while waiting for archive merge
- **WHEN** the milestone has been closed, lost its release title, gained open issues, lost all closed issues or cannot be refreshed
- **THEN** the host skips closure

#### Scenario: Archive verification
- **WHEN** automatic archiving is enabled and an archive PR merges
- **THEN** the host refreshes origin/main and verifies that all original and newly referenced changes are absent before closure, leaving the milestone open on incomplete data or remaining changes
