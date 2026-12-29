# Proposal

## Why

The milestone archive coder resolves structured OpenSpec deltas and moves change directories. A read-only planner can establish which archives have a reproducible result before the factory takes responsibility for applying them.

## What Changes

- Build a Go planner that computes exact specification edits and archive moves from a snapshot of the requested changes.
- Classify inputs that need interpretation separately from invalid snapshots. Return diagnostics without an applicable partial plan.
- Replay representative historical archives against their original inputs and account for differences.

## Capabilities

### New Capabilities

- `openspec-archive-planner` defines read-only planning and validation for OpenSpec archives.

### Modified Capabilities

## Impact

Phase 2A adds an internal package and offline fixtures. Archive execution, GitHub publication and release eligibility continue through the existing milestone workflow. Applying plans and running project checks are a separate phase.
