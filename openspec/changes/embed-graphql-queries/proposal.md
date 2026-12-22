# Proposal

## Why

Sixteen GitHub GraphQL operations are split between Go literals, format strings and concatenated selections. Keeping the documents together makes changes to fields and pagination easier to review.

## What Changes

- Embed query documents and shared selections in the factory binary.
- Preserve the exact requests, including optional promotion events and comment nodes.
- Compare generated queries with the original builders and test the dynamic variants.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

None. This is a source organization change.

## Impact

Only the GitHub client and its tests change. The product version, dependencies, GitHub permissions, request count and CLI contract stay the same.
