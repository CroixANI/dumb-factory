## Why

Branch preparation, ownership checks, commit recovery and cleanup share a 1,137-line file. The distance between release decisions and their failure paths makes it hard to trace which actions can remove a checkout.

## What Changes

- Keep preparation and verification together and group release, retention and failure handling in one file.
- Move worktree metadata, ownership checks and commit preservation into focused files within `internal/git`.

## Capabilities

The existing workspace and review resume requirements stay unchanged.

## Impact

Only declarations from `branch_worktree.go` move. Callers, Git commands, recovery data and dependencies stay unchanged.
