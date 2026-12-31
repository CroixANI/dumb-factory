# Proposal

## Why

If `main` requires up-to-date branches, GitHub blocks the merge of a factory PR that is behind. The factory sees a clean branch and waits. A person then uses **Update branch**, and the factory treats that commit as an external change and stops CI and conflict recovery on the PR. See issue #701.

## What Changes

- The factory updates its own Ready PR when the branch is behind `main` and `main` requires up-to-date branches, through a ruleset or classic protection.
- The factory accepts the new head as its own only after it verifies that the commit is a clean merge of `main` into the previous head.
- CI and conflict recovery continue on the accepted head. The update starts no agent and uses no conflict repair.
- Two pull requests deliver the change. The first covers workers that wait for merge: issue, resumed and archive PRs. The second covers Ready PRs that released their slot and idle reconciliation, also after a restart.

## Capabilities

### New Capabilities
None.

### Modified Capabilities
- `issue-claim-tracking`: updates of factory branches behind `main` and ownership of the resulting head.

## Impact

Merge monitoring in `internal/delivery`, GitHub reads and one write in `internal/github`, and commit verification in `internal/git`. The write needs the access that `gh` already uses to push. No configuration, dependency or stored format changes.
