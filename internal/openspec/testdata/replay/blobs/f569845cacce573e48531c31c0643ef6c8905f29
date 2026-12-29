# Proposal

## Why

Two Ready PRs occupied both worker slots for almost a day in a [sample of 23 merged runs](../../../docs/ready-pr-slot-analysis.md). Let operators keep independent work moving while retaining human control of merges and a bound on pending reviews.

## What Changes

- Opt in with a positive `max_open_issue_prs` in continuous mode. Keep today's behavior by default and under `--once`.
- After verified Ready publication, transfer monitoring and the issue claim to a background watcher and release the checkout and slot. Include PRs promoted through explicit resume by a running owner. Keep foreground resume unchanged.
- Reserve capacity before starting new work. Count distinct open issue-linked PRs, including manual PRs and Drafts, plus unpublished reservations.
- Give confirmed conflicts and failed GitHub Actions checks priority in the existing worker pool. Preserve approval, ownership, hold, retry and merge rules.
- Distinguish waiting PRs from occupied slots in telemetry and the dashboard.

## Capabilities

### New Capabilities

### Modified Capabilities

- `worker-pool` gains bounded admission, slot reuse and reporting for waiting PRs.
- `issue-claim-tracking` gains exclusive transfer of claims, background observation and repair admission across slot reuse.

## Impact

Changes would span configuration, GitHub discovery, factory scheduling, delivery, worktree cleanup, telemetry and dashboard wiring. More simultaneous PRs can increase API traffic and conflicts. The proposal keeps the existing single process, single telemetry writer and standard library dependencies. Archive delivery and merge authority stay unchanged.
