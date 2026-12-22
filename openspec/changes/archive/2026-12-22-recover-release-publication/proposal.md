# Proposal

## Why

A failure after the milestone workflow pushes a protected tag can leave a release missing or incomplete. The current retry sees the tag and skips publication.

## What Changes

- Allow milestone and tag push runs to finish publishing the verified event commit.
- Preserve existing tags and uploaded files. Stop on conflicts and leave complete published releases alone.

## Capabilities

### New Capabilities

- `release-publication` covers the repository's GitHub Release workflow and retries.

### Modified Capabilities

None. The factory still ends its work at milestone closure.

## Impact

Only the release workflow and a runner-side Go helper change. The factory binary, release filenames and workflow permissions stay the same.
