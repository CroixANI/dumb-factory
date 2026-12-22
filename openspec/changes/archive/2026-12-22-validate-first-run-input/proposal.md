# Proposal

## Why

An interrupted first run can save empty settings. The next launch loads the broken file and skips setup.

## What Changes

Require six complete answers and validate the repository, coder and workflow skill before saving. Keep the optional label and numeric defaults.

## Capabilities

### New Capabilities

- `first-run-setup` covers interactive configuration before the first launch.

### Modified Capabilities

None.

## Impact

Only interactive setup changes. Existing files, JSON parsing and persistence keep their current behavior.
