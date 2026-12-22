# Spec Delta

## ADDED Requirements

### Requirement: Private submission workspace
The host SHALL allocate fresh private MCP state outside the checkout for each submission attempt, independently of worktree lifetime.

#### Scenario: Repositories, slots and retries
- **WHEN** concurrent repositories process the same issue number or a slot retries a review in the same checkout
- **THEN** each attempt has unique configuration, identity and result paths and cannot consume another attempt's record

#### Scenario: Cleanup
- **WHEN** an invocation completes, pauses, fails or is cancelled
- **THEN** the host stops its children and performs bounded cleanup of only the owned temporary state, preserving sibling runs, telemetry, transcripts and the checkout lifecycle
- **AND** unsafe paths or failed cleanup block acceptance
