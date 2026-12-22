# Proposal

## Why

Long shell stubs obscure the assertions in subprocess tests. Embedding paths and payloads in shell source also mixes fixture data with executable instructions.

## What Changes

- Move multi-step CLI, delivery, factory, release and runner stubs into package-local testdata.
- Keep short inline commands and Git wrapper fragments near their assertions.
- Keep temporary executable installation, test isolation and platform skips in Go.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

None. This change only reorganizes tests.

## Impact

Test files and fixtures only. No product version change, production shell dependency, release workflow or distributed asset change.
