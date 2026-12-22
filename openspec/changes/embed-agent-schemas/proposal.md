# Proposal

## Why

Runner schemas are built from long Go strings and shared fragments. A reviewer has to reconstruct each document to verify which properties a provider requires.

## What Changes

- Store the default coder, strict coder, host edit, reviewer and two MCP tool schemas as standalone formatted JSON.
- Embed and compact the documents once, preserving the bytes passed to each consumer.
- Test shared properties and deliberate differences between variants.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

None. The existing provider and submission contracts stay intact.

## Impact

Only runner resources, schema initialization and tests change. No new dependencies, runtime files, configuration, permissions or product version changes.
