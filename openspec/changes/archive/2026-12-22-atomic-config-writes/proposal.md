# Proposal

## Why

Writing directly to the config path can truncate a working file on failure and preserve overly broad permissions. Two processes can also finish first-run setup before either acquires repository ownership.

## What Changes

- Publish complete configuration files with mode `0600` on Unix.
- Let only the first setup to create the file succeed. Keep the questions and JSON format unchanged.

## Capabilities

### New Capabilities

- `config-persistence` covers replacement and first-run creation of local configuration.

### Modified Capabilities

None.

## Impact

Configuration and telemetry share a standard-library file writer. Each package retains its own publication policy.
