# Proposal

## Why

Large GitHub replies, agent streams and expected documents obscure test setup and assertions. Some fixtures also run inside helper processes with isolated working directories.

## What Changes

- Move large payloads and expected outputs into package-local testdata.
- Keep small cases and scenario decisions in Go. Embed test resources for reliable access from subprocesses.
- Preserve exact input bytes, including incomplete records and final newline differences.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

None. Production behavior and log messages are unchanged.

## Impact

Tests and test utilities only. No product version changes or new external dependencies.
