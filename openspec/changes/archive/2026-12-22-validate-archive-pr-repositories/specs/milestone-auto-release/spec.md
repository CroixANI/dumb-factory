## ADDED Requirements

### Requirement: Repository identity during archive PR lookup
The host SHALL validate the head and base repository names before using them to decide whether an archive PR belongs to the configured repository. A missing full name or a path component equal to `.` or `..` SHALL count as incomplete data.

#### Scenario: Malformed name during archive recovery
- **WHEN** a lookup after a quota pause returns an otherwise matching archive PR with a head of `../repo` or a base of `org/.`
- **THEN** the host retries the lookup before resuming the archive or reusing the PR

#### Scenario: Direct archive PR lookup for a repository with a leading dot
- **WHEN** `FindOpenArchivePR` is called directly for `org/.github` and an otherwise eligible archive PR lists `Org/.GitHub` as both its head and base repository
- **THEN** `FindOpenArchivePR` returns the matching PR with its original URL unchanged

#### Scenario: Confirmed identity conflict
- **WHEN** GitHub reports a deleted head repository on the archive branch or a different valid base repository for a matching head
- **THEN** the host reports an identity conflict and leaves the milestone open
