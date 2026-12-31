# pr-review-resume Specification

## Purpose

Let an operator resume an interrupted automated review on the same Draft and branch after the original worker has gone away.

## Design rationale

A saved record describes local intent. Resume checks it against fresh remote evidence and requires the confirmed pushes and current head to form a coherent history. A lost push reply can mean the server applied the change. Replaying a pending operation without resolving that ambiguity could publish a second change. The push path records intent before dispatch and rechecks the branch and destination in the private hook. A stopped Git command can leave a hook running, so cleanup retains any checkout whose writers may still be active.

## Requirements

### Requirement: Explicit admission under one repository owner

The CLI SHALL accept `dumb-factory resume --pr <positive integer>` for the current repository. It MUST use a slot under the running scheduler or acquire exclusive repository ownership for a targeted run. Only the owner may invoke harnesses or change GitHub. The command SHALL report the PR, expected head and disposition. Exit 0 means scheduler admission or successful standalone completion. Exit 2 means invalid arguments. Exit 1 means refusal, unconfirmed admission or operational failure.

#### Scenario: Running factory
- **WHEN** a running scheduler has capacity and accepts a validated request
- **THEN** the CLI reports acceptance with a request ID and exits once the scheduler has reserved the slot and claims. The owner's outcome reports the review result

#### Scenario: Factory stopped
- **WHEN** the command acquires ownership and the PR is eligible for continuation or promotion readback
- **THEN** it handles only that PR, reports the outcome and releases ownership without waiting for merge, polling unrelated issues or running release automation
- **AND** exit 0 requires verified Ready, checkpoint retirement and successful worktree cleanup

#### Scenario: Duplicate, busy or unavailable owner
- **WHEN** the issue or PR is active, all slots are occupied, the owner is shutting down or running a single batch, or the 30-second admission deadline expires without a confirmed reply
- **THEN** the CLI reports busy, refused or unconfirmed as appropriate and never starts a competing worker
- **AND** a reservation can already exist when its acknowledgement is lost
- **AND** an expired unclaimed request cannot start later

#### Scenario: Invalid invocation
- **WHEN** the number is absent, repeated, nonpositive or malformed, or the invocation includes extra positional arguments or conflicting run flags
- **THEN** the command returns usage before any dispatch or GitHub mutation

### Requirement: Verified recovery context

The owner MUST verify a single open issue, a configured reviewer, complete review history and authorization for the next step. New review or fix work requires an open same-repository factory Draft targeting `main` with a matching branch and head. The owner SHALL preserve the normal open-PR claim for issue discovery. Only explicit resume may override a verified technical handoff for that head.

#### Scenario: Legacy fix interruption
- **WHEN** a Draft without a checkpoint has a verified factory request for changes at round 1/3 on the current SHA followed by the corresponding technical fix failure and automatic handoff label
- **THEN** if the lower of the recorded and configured budgets allows another round, the owner recovers the original findings, starts the Developer fix on that branch and reviews the verified fix commit in round two

#### Scenario: Unsafe or ambiguous recovery
- **WHEN** the head changed externally, history is incomplete or untrusted, the PR is closed, merged, conflicting or of unknown mergeability, ownership is ambiguous, a human hold, blocking review state or exhausted budget applies, or the PR is already Ready without an eligible saved promotion attempt to reconcile
- **THEN** the owner refuses with a specific reason and leaves the branch, comments and labels intact
- **AND** it distinguishes unknown mergeability from confirmed conflicts

### Requirement: Restart-safe, bounded continuation

The host SHALL retain a durable per-PR record outside disposable worktrees for interrupted reviews. On explicit resume it MUST reconcile the record with GitHub, preserve completed rounds and resume only the first unconfirmed safe step. It MUST never force-push, create a replacement PR, merge or bypass CI.

#### Scenario: Restart during review or after push
- **WHEN** verified history authorizes the pending review after an interruption or after a recorded fix lands at the expected remote head
- **THEN** the reviewer runs on the verified SHA at the pending round without repeating a completed fix, push or comment
- **AND** an inherited ordinary review or a landed fix without publication provenance can save an evidence-only verdict. When the verdict cannot be authorized for publication, continuation stops as `unsettled`

#### Scenario: Approval already published
- **WHEN** the unchanged head has a durably confirmed approval and fresh evidence proves resume owns the promotion
- **THEN** the owner can dispatch Ready once without another review. For a held Draft it first removes only the proven automatic technical handoff label and confirms the removal. It saves each intent before dispatch and preserves human holds, other labels and review history
- **AND** a saved label-removal or Ready attempt with an interrupted or ambiguous response is resolved only by fresh evidence of the matching GitHub event and current state. The owner never dispatches that attempt again
- **AND** a legacy Ready failure, insufficient promotion provenance, a human hold or missing readback evidence stops continuation

#### Scenario: Quota or uncertain write
- **WHEN** a provider pauses or an external write has an uncertain outcome
- **THEN** quota handling preserves the pending step and round. The owner settles a pending external write only with positive readback and dispatches a write only when it has evidence the write has never been sent
- **AND** if evidence is insufficient it stops safely, retains recovery evidence and releases the slot without duplicating side effects

#### Scenario: Concurrent change during recovery
- **WHEN** an external push, new hold or branch switch is detected before publication
- **THEN** stop automated publication, preserve unpushed work and report the reason without marking the PR Ready

### Requirement: Resume work delivered during shutdown
The host SHALL save the review state of a Draft that a shutdown leaves without a finished review. Explicit resume SHALL continue from that state under the existing checks. A restart SHALL NOT continue it automatically.

#### Scenario: Draft without a started review
- **WHEN** a shutdown published an implementation or a repaired head as a Draft and no review of that head started
- **THEN** explicit resume starts the pending review round on that head

#### Scenario: Review or fix delivered before exit
- **WHEN** a shutdown stopped after a review comment or a pushed fix
- **THEN** explicit resume continues with the fix, the promotion or the next review without repeating the comment, fix or push
- **AND** a review that follows the repair of a Ready PR has no such state, so the host hands its Draft over as a [stop after a repair](../issue-claim-tracking/spec.md)

#### Scenario: State cannot be saved
- **WHEN** the review state of a published Draft cannot be saved
- **THEN** the factory logs that this pull request needs manual handling, and the open pull request keeps its issue claimed

#### Scenario: Interrupted foreground resume
- **WHEN** the first signal arrives during a foreground resume before verified Ready
- **THEN** the current turn finishes and its result is delivered, the command reports that it was stopped by a shutdown and exits with code 1
