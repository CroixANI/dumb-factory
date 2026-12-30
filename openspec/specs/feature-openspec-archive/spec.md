# feature-openspec-archive Specification

## Purpose

Let a maintainer request OpenSpec archival for a completed Feature that has no release milestone.

## Requirements

### Requirement: Explicit Feature archive command
The factory SHALL accept `dumb-factory archive --feature <number>` in the configured repository. It SHALL require a completed Feature without a milestone and fresh evidence that all its children are closed.

#### Scenario: An open release owns a referenced change
- **WHEN** a selected change is referenced by an open release milestone or one of its Features
- **THEN** the command leaves the change to the milestone archive workflow

#### Scenario: Another factory owns the repository
- **WHEN** the command cannot acquire the repository lock because the factory is running
- **THEN** it reports contention before fetching, launching an agent or writing to GitHub

#### Scenario: A child remains open
- **WHEN** a child is open or cannot be verified
- **THEN** the command refuses the archive before launching a coder

#### Scenario: Referenced changes are already absent
- **WHEN** all explicitly referenced changes are confirmed absent from the pinned main revision
- **THEN** the command reports no work without opening a PR

### Requirement: Publish or reuse a verified Feature archive
The command SHALL publish at most one open archive PR for the verified Feature archive. It SHALL return the PR URL and perform no milestone or release action.

#### Scenario: A verified archive is already open
- **WHEN** the existing PR matches recorded repository, Feature, request fingerprint, branch and head evidence
- **THEN** the command returns its URL without launching the coder

#### Scenario: PR provenance cannot be confirmed
- **WHEN** provenance is missing, the request changed, the PR head changed or the prior archive PR closed without merging
- **THEN** the command reports a handoff with the PR URL when available and does not launch a coder or publish a replacement

#### Scenario: A prior archive merged
- **WHEN** verified merge evidence exists and all originally selected changes are confirmed absent from main
- **THEN** the command reports no work

### Requirement: Limit Feature archive writes
The command SHALL verify the host-committed diff against the path scope derived from its pinned source. It SHALL allow only selected change paths, their exact archive destinations and main spec files for affected capabilities. Feature archive branches SHALL be outside automatic repair admission.

#### Scenario: The host commit changes another file
- **WHEN** the commit includes a path outside the allowed set
- **THEN** the command refuses publication

#### Scenario: Archive repair would be needed
- **WHEN** the foreground archive encounters a conflict
- **THEN** it reports the conflict without launching a repair coder
- **AND** a later idle pass performs no automatic repair or escalation write for that Feature archive branch

#### Scenario: Comparison is enabled
- **WHEN** the host verifies a fresh Feature archive commit with comparison enabled
- **THEN** the factory uses the existing comparison and records the outcome with Feature identity
