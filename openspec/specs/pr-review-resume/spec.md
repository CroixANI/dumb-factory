# pr-review-resume Specification

## Purpose

Let an operator resume an interrupted automated review on the same Draft and branch after the original worker has gone away.

## Requirements

### Requirement: Explicit admission under one repository owner

The CLI SHALL accept `dumb-factory resume --pr <positive integer>` for the current repository. It MUST use one existing worker slot or acquire exclusive repository ownership for a targeted run. Only the owner may invoke harnesses or change GitHub. The command SHALL report the PR, expected head and disposition. Exit 0 means accepted by the running scheduler or completed successfully in standalone mode, 2 means invalid arguments and 1 means refusal, unconfirmed admission or operational failure.

#### Scenario: Running factory
- **WHEN** a running scheduler has capacity and accepts a validated request
- **THEN** the CLI reports acceptance with a request ID and exits without launching a second factory or claiming that review succeeded

#### Scenario: Factory stopped
- **WHEN** the command acquires ownership and the Draft is eligible
- **THEN** it handles only that PR, reports the outcome and releases ownership on completion without waiting for merge, polling unrelated issues or running release automation

#### Scenario: Duplicate, busy or unavailable owner
- **WHEN** the issue or PR is active, all slots are occupied, the owner is shutting down or running a single batch, or admission cannot be confirmed within 30 seconds
- **THEN** the CLI reports busy, refused or unconfirmed as appropriate and never starts a competing worker
- **AND** an expired unclaimed request cannot start later

#### Scenario: Invalid invocation
- **WHEN** the number is absent, repeated, nonpositive or malformed, or the invocation includes conflicting run flags
- **THEN** the command returns usage before any dispatch or GitHub mutation

### Requirement: Verified recovery context

The owner MUST verify a single open issue, an open same-repository factory Draft targeting main, matching branch and head, configured reviewer, complete review history and remaining authorization for the next step. It SHALL preserve the normal open-PR claim for issue discovery. Only explicit resume may override a verified technical handoff for that head.

#### Scenario: Legacy fix interruption
- **WHEN** a Draft without a checkpoint has a verified factory request for changes at round 1/3 on the current SHA followed by the corresponding technical fix failure and automatic handoff label
- **THEN** the owner recovers the original findings, starts the Developer fix on that branch and retains round 2/3 for review of the new commit

#### Scenario: Unsafe or ambiguous recovery
- **WHEN** the head changed externally, history is incomplete or untrusted, the PR is closed, merged, Ready, conflicting or of unknown mergeability, ownership is ambiguous, or a human hold, risk gate or exhausted budget applies
- **THEN** the owner refuses with a specific reason and leaves the branch, comments and labels intact
- **AND** it distinguishes unknown mergeability from confirmed conflicts

### Requirement: Restart-safe, bounded continuation

The host SHALL retain a durable per-PR record outside disposable worktrees for interrupted reviews. On explicit resume it MUST reconcile the record with GitHub, preserve completed rounds and resume only the first unconfirmed safe step. It MUST never force-push, create a replacement PR, merge or bypass CI.

#### Scenario: Restart during review or after push
- **WHEN** review was interrupted before a verdict or a previously recorded fix commit is already the remote head
- **THEN** the reviewer runs on the verified SHA at the pending round without repeating a completed fix, push or comment

#### Scenario: Approval already published
- **WHEN** a verified approval exists for the unchanged head and only promotion failed
- **THEN** the owner retries promotion without another review, removes only the verified automatic technical handoff label and preserves other labels and review history

#### Scenario: Quota or uncertain write
- **WHEN** a provider pauses or an external write has an uncertain outcome
- **THEN** quota handling preserves the pending step and round, and the owner reconciles uncertain writes before retrying
- **AND** if evidence is insufficient it stops safely, retains recovery evidence and releases the slot without duplicating side effects

#### Scenario: Concurrent change during recovery
- **WHEN** an external push, new hold or branch switch is detected before publication
- **THEN** stop automated publication, preserve unpushed work and report the reason without marking the PR Ready
