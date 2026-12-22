## ADDED Requirements

### Requirement: Repository identity during archive PR lookup
The host SHALL validate the head and base repository names before using them to decide whether an archive PR belongs to the configured repository. A missing full name or a path component equal to `.` or `..` SHALL count as incomplete data.

#### Scenario: Malformed name during archive recovery
- **WHEN** a lookup after a quota pause returns an otherwise matching archive PR with a head of `../repo` or a base of `org/.`
- **THEN** the host retries the lookup before resuming the archive or reusing the PR

#### Scenario: Matching repository with a leading dot
- **WHEN** an otherwise eligible archive PR for `org/.github` lists `Org/.GitHub` as both head and base repository
- **THEN** the host reuses the PR and preserves the spelling of its URL

#### Scenario: Confirmed identity conflict
- **WHEN** GitHub reports a deleted head repository on the archive branch or a different valid base repository for a matching head
- **THEN** the host reports an identity conflict and leaves the milestone open
