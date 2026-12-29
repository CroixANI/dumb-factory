# openspec-archive-planner Specification

## Purpose

Define the read-only plan used to reproduce a supported OpenSpec archive from a repository snapshot.

## Requirements

### Requirement: Reproducible archive plan
The planner SHALL compute a complete ordered plan from a fixed revision, date and snapshot. It SHALL operate without consulting a clock, filesystem, Git process or network. It SHALL preserve archived files and include expected before and after content for each edit.

#### Scenario: Move a change without delta files
- **WHEN** a selected change has only planning documents
- **THEN** the plan moves those files byte for byte and includes no spec edits

#### Scenario: Archive a change with unchecked tasks
- **WHEN** a selected change contains unchecked tasks
- **THEN** the plan reports their locations and preserves the checklist

#### Scenario: Repeat planning
- **WHEN** equivalent snapshots with the same revision, date and selected changes arrive in different inventory orders
- **THEN** the edit list, contents and diagnostics are identical

#### Scenario: No edits are needed
- **WHEN** all selected changes are confirmed absent
- **THEN** the planner returns a no-work result with notices for the absent sources

### Requirement: Apply unambiguous requirements
The planner SHALL use explicit requirement names, preserve untouched blocks and apply supported ADDED, MODIFIED, REMOVED and RENAMED operations.

#### Scenario: Rename and modify within one change
- **WHEN** a delta renames a requirement and modifies it by its new name
- **THEN** the plan replaces that block at its original position under the new name

#### Scenario: Create a capability
- **WHEN** a single change adds a capability with an explicit Purpose and ADDED requirements
- **THEN** the plan produces a main spec titled `<capability> Specification` with Purpose and Requirements sections and preserves the scenarios

#### Scenario: Preserve the existing document format
- **WHEN** a delta modifies a requirement in a valid CRLF main spec that has no final newline
- **THEN** the plan preserves CRLF and the absence of a final newline

#### Scenario: Changes share a capability
- **WHEN** two changes modify disjoint requirements in the same capability
- **THEN** the plan includes one spec edit containing both modifications

### Requirement: Reject ambiguous or unsafe plans
The planner SHALL distinguish unsupported content from invalid snapshot state. Either outcome SHALL carry a diagnostic and omit applicable edits.

#### Scenario: Content requires interpretation
- **WHEN** selected deltas overlap, a new capability lacks Purpose or a requirement target is missing
- **THEN** the planner identifies the relevant path and reason as unsupported

#### Scenario: Snapshot is unsafe
- **WHEN** an input is unavailable, an entry has an unsafe path or type, or a destination already exists
- **THEN** the planner reports invalid state

#### Scenario: Batch reaches the edit budget
- **WHEN** source deletions, destination additions and spec edits exceed 512 paths in total
- **THEN** the planner reports unsupported scope and emits no applicable plan

### Requirement: Verify planned documents
The planner SHALL verify the complete result before returning edits. Every resulting main spec SHALL have the canonical title, exactly one Purpose and Requirements section, and unique requirements with scenarios. Delta section headings outside code fences SHALL be absent.

#### Scenario: One delta fails verification
- **WHEN** the planner can apply one change but a second change would produce an invalid document
- **THEN** the planner reports the failure for the batch and emits no applicable edits
