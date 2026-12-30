# Spec Delta

## MODIFIED Requirements

### Requirement: Recheck each agent invocation
The factory SHALL recheck visibility and applicable approval immediately before
each coder or reviewer invocation, including fixes, conflict repairs, quota
retries and explicit resume. PUBLIC and INTERNAL launches SHALL require an
associated issue snapshot except for explicitly enabled milestone archive runs.
An explicit Feature archive SHALL use the closed Feature snapshot and its scoped
maintainer authorization.

#### Scenario: Revocation between selection and launch
- **WHEN** approval is withdrawn after selection but before the next agent invocation
- **THEN** the next invocation is refused even if the worker already holds a slot

#### Scenario: Repair a published issue pull request after restart

- **WHEN** the factory recovers a published issue pull request for conflict or CI repair
- **THEN** each agent launch MUST use the freshly loaded issue for approval checks, including its number, title and body
- **AND** revoked approval MUST prevent launch and publication
- **AND** an archive repair MUST NOT inherit approval from an unrelated issue

#### Scenario: Unbound work
- **WHEN** a recovered conflict repair has no associated issue snapshot in a public repository
- **THEN** the factory does not launch an agent for that work

## ADDED Requirements

### Requirement: Authorize explicit Feature archives
The factory SHALL require a local explicit request, verified repository identity and visibility, authenticated write access and a freshly verified completed Feature. The authorization SHALL cover only that Feature archive request.

#### Scenario: The maintainer confirms public or internal archive inputs
- **WHEN** a new PUBLIC or INTERNAL archive launch is requested
- **THEN** the command requires explicit change names that match the verified active set
- **AND** the coder receives the verified names and Feature number without the Feature title or body

#### Scenario: The request stays eligible
- **WHEN** the command verifies the same completed Feature, its content and child evidence before launch and publication
- **THEN** the archive may use the configured coder and host publisher

#### Scenario: The request becomes stale
- **WHEN** the Feature or child evidence changes or authority can no longer be verified
- **THEN** the next launch or publication is refused

#### Scenario: Another agent role is requested
- **WHEN** review, issue implementation or conflict repair tries to use Feature archive authorization
- **THEN** the factory refuses that authorization
