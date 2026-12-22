## Why

Archive lookup accepts `.` and `..` as repository path components. A malformed head can look like a fork and allow a duplicate archive run. A malformed base can stop a retry after a quota pause.

## What Changes

- Validate the head and base repository names before comparing them to the configured repository.
- Treat dot segments as incomplete data and preserve case-insensitive matches for names such as `Org/.github`.

## Capabilities

### Modified Capabilities

- `milestone-auto-release` distinguishes malformed repository names from confirmed archive PR identity conflicts.

## Impact

Only GitHub archive PR discovery changes. The release reconciler already handles incomplete data and confirmed conflicts separately.
