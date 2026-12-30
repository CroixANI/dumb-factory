# Public issue approval Specification

## Purpose

Define when the factory may spend agent capacity on work from a public or
internal repository. Issue approval applies to a specific open issue. Automatic archive launches use a separate milestone check. It does not
sandbox the agent or terminate a process that has already started.

## Requirements

### Requirement: Verify visibility and approval before dispatch
The factory SHALL verify the target repository identity and visibility during
discovery. For PUBLIC and INTERNAL repositories it SHALL require a verified
`agent:ready` grant in addition to the configured issue filter and ordinary
eligibility checks. It SHALL defer unapproved candidates before slot allocation.

#### Scenario: An external task lacks approval
- **WHEN** an unblocked public issue has only a task label and `issue_label` is empty
- **THEN** the factory skips it and may select a later approved issue

#### Scenario: An operator configures a different label
- **WHEN** an internal repository requires `triaged` and an issue has only `agent:ready`
- **THEN** the issue remains ineligible until both requirements are met

#### Scenario: Private repository
- **WHEN** GitHub confirms the configured repository is PRIVATE
- **THEN** the configured label filter remains optional and no additional public grant is required

#### Scenario: Unverified target
- **WHEN** GitHub returns an unknown visibility, a different repository or a failed visibility read
- **THEN** the factory does not dispatch work from that read

### Requirement: Bind approval to the authenticated maintainer and issue content
For PUBLIC and INTERNAL repositories the factory SHALL verify that the
authenticated GitHub account has WRITE, MAINTAIN or ADMIN permission and
personally applied the current `agent:ready` label. The issue number, title
and body SHALL match the selected snapshot and the issue SHALL remain open.
The factory SHALL reject missing or ambiguous evidence.

#### Scenario: Valid grant
- **WHEN** the authenticated maintainer labels the reviewed issue after its last edit and all eligibility checks pass
- **THEN** the issue may be dispatched even if other unrelated labels were subsequently added

#### Scenario: A comment or another account claims approval
- **WHEN** a comment requests a launch or the latest grant was made by another account
- **THEN** neither authorizes a launch

#### Scenario: Approval becomes stale
- **WHEN** the issue is renamed or reopened after the grant, the label is removed, or the last edit is at or after the grant timestamp
- **THEN** the factory refuses the launch until a fresh grant can be verified against the current content

#### Scenario: Evidence exceeds the read limits
- **WHEN** the issue has more than 100 labels or the latest 100 relevant timeline events cannot establish a valid grant
- **THEN** the factory refuses the launch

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

### Requirement: Authorize automatic archives by release milestone

The factory SHALL scope automatic archive authorization to the archive coder
and require both local milestone closure and OpenSpec archiving settings.
It SHALL verify repository identity and visibility on each attempt.

#### Scenario: Completed public or internal release

- **WHEN** all tasks and the Feature have closed and an eligible release has active changes
- **THEN** the archive coder MAY run without an open issue only after confirming authenticated write access, the same open milestone number, title and description, and zero open issues
- **AND** this authorization MUST NOT apply to implementation, review, fix or conflict calls

#### Scenario: Recheck after a pause

- **WHEN** a milestone changes, an issue reopens, write access is revoked or the public or internal check is incomplete before a retry
- **THEN** the factory MUST refuse that archive invocation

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
