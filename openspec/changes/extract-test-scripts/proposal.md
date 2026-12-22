# Proposal

## Why

Shell fixtures require an interpreter and external utilities. They prevent otherwise portable subprocess tests from running on Windows.

## What Changes

- Replace standalone and inline test scripts with native Go fixture commands.
- Preserve real subprocess, stream, cancellation, Git hook and worktree behavior.
- Remove shell-only skips and keep platform constraints for OS-specific behavior.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

None. Production behavior is unchanged.

## Impact

Test infrastructure only. No runtime dependency, release workflow or product version changes.
