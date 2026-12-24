# Design

## Context

`factory.Pool` currently uses active issues to count slots, protect claims and decide when to exit. Worker completion also drives merge suppression and cooldowns. In delivery, the merge monitor can call repair logic using the original checkout. The process-local PR registry grants exclusive access to repair state. These responsibilities must survive checkout removal. See [proposal](proposal.md) and [measurements](../../../docs/ready-pr-slot-analysis.md).

## Goals / Non-Goals

Allow bounded progress on independent issues with the current coder concurrency. Preserve human merge authority, existing provider gates, fresh identity checks and single-writer telemetry. Keep archive work, manual Draft recovery and persistent worktree proposals independent. Increasing slots alone also increases peak concurrent harness use.

## Decisions

### Separate slot ownership from issue ownership

The coordinator owns slot assignments, reservations, pending PRs and a FIFO repair queue. Identify PRs by normalized repository and number. Keep the issue number, dispatch reopen count, run ID and a generation per transfer. Delivery retains the exclusive registry entry with the expected branch, current and previous SHA and remaining repair budget. A pending record carries no checkout pointer or closures over a worker. Ignore stale generations and accept each terminal event once.

| Transition | Slot | Claim and capacity |
| --- | --- | --- |
| New dispatch | Acquire | Reserve one place and claim issue |
| Verified Ready | Release after acknowledged transfer and cleanup | Replace reservation with PR identity |
| Waiting or queued | Free | Retain claim and counted PR |
| Repair | Reacquire from pool | Keep same PR and budget |
| Merged or closed | Release if held | Apply reopen guard or cooldown before retiring claim |

Use a distinct handoff event. Existing `WorkHandoff` records a successful human escalation and would finish the run early. During transfer, park the watcher until cleanup is acknowledged. On refused transfer continue inline monitoring. On cleanup failure quarantine the slot and stop new dispatch with a diagnostic and bounded shutdown. Cancellation must unblock both sides of the exchange.

After continuous resume verifies Ready, retires the checkpoint and completes cleanup, transfer the existing PR registry entry and issue claim to the same watcher. Count the already open PR once. Do not release the registry entry when the resume worker exits after transfer. Keep the resume outcome separate from the terminal run result. A refused transfer retains inline monitoring. Foreground resume still exits after verified Ready, retirement and cleanup.

### Count PRs before dispatch

Extend complete GitHub claim discovery to return distinct PR identities alongside all issue claims. An issue-to-URL map alone loses multiple PRs for one issue. Count the union of open linked PRs and locally tracked PRs plus unpublished reservations. Match each reservation to its publication once, including a PR observed before worker completion. While identity is uncertain, conservatively underfill. Release failed unpublished reservations after worker cleanup and refresh discovery before new starts.

Use the case-insensitive repository name and PR number as the counting key. Before a worker reports its verified publication, count its reservation even if discovery lists a PR linked to the same issue. Once the worker reports the PR, count that identity once across local claims and discovery, including while a listing omits it. Accepted resume work already has a PR identity. Recheck capacity under the slot lock when reserving, since a resume can acquire a slot during issue selection.

Admit the minimum of free slots and nonnegative remaining capacity. Manual, held and Draft PRs linked by existing claim rules consume capacity without granting write permission. External publications can exceed the limit between reads. Never close excess PRs. When the limit is reached, wake on watcher events and continue periodic discovery so manual closures unblock the pool.

### Observe separately and repair in a slot

Use one cancellable read-only polling loop per repository with fair rotation, bounded GitHub calls and per-PR retry deadlines. Reuse monitor classification, terminal confirmation and previous-head handling. A goroutine per PR could create bursts of simultaneous reads. Inconclusive reads keep ownership. Continue polling queued PRs for closure or changed conditions during provider pauses.

Before fresh issue selection, admit the oldest eligible repair into a free slot through the provider gate. Re-read PR identity, labels and mergeability. Drop resolved conflicts back to observation and process terminal outcomes immediately. For confirmed eligible conflicts, prepare a fresh worktree at the verified branch and check its head. Reuse the Draft, repair, verification, push and review flow with all existing pre-write checks. Return to observation on Ready. Apply existing escalation behavior on unsafe changes. An escalated open PR continues to count through discovery.

Observe failed GitHub Actions checks for the exact PR and head, including resumed PRs. Coalesce conflict and CI signals into one queue entry per PR. Recheck both at admission and handle a current conflict first. Discard stale CI evidence after a head change. Revalidate the failed run and attempt, claim, approval, holds and fresh checkout before recovery. Only a worker may rerun jobs or invoke the coder. Preserve the existing escalation rules for blocked jobs and uncertain reruns.

The pool polls one due PR at a time and moves it to the back of the rotation. Each read has a deadline and schedules the next poll using the observer's retry delay. A failed read retains the claim and withholds admission until fresh evidence is available. The next watcher deadline can wake the pool while all slots are occupied, discovery is backing off, or the provider is paused.

| From | Observation or event | To |
| --- | --- | --- |
| Waiting | Confirmed conflict or failed Actions run on the eligible head | Queued at the FIFO tail |
| Queued | Repeated eligible signal | Queued in the same position |
| Queued | Signal disappears, ownership is uncertain, or the head becomes ineligible | Waiting |
| Queued | Free slot, fresh eligible observation and open provider gate | Repairing in the assigned slot with the same claim |
| Repairing | Worker returns the Ready PR | Waiting with a new claim generation |
| Waiting or queued | Verified merge or closure | Retired with the original merge guard or closure policy |

The queue stores the PR being watched. Admission reads its current signals again. A conflict awaiting confirmation defers CI, and a confirmed conflict takes precedence even if the CI read fails. Only an eligible clean head can supply a CI run and attempt to a repair worker. Returning from repair starts a fresh observation before another request can be queued.

### Preserve recovery and observability

Suppress duplicate idle repairs through registry ownership. Keep release reconciliation gated until workers, repair queue and monitored runs drain, matching the prior lifecycle boundary. On shutdown cancel watchers, drain workers, finish telemetry and release the lock in order. On restart recover interrupted runs using existing semantics. Rebuild open claims and register eligible Ready PRs using existing attribution checks before allowing fresh work. Never infer ownership from a claim alone. Keep the process-local conflict budget separate from the durable CI budget. Reserve each coder attempt or rerun before dispatch. Preserve the three-attempt CI limit per PR across pushes and restarts and deduplicate reruns by run ID and attempt.

Within one process keep the original run ID through waiting and repair. Send transitions to the existing writer. Expose waiting PRs separately from active slot assignments in state, static and live views. Keep historical slot attribution, record each wait interval once and show the actual new slot on repair. A recovered run links back by PR identity without replaying prior usage.

## Risks / Trade-offs

- A large queue may increase conflicts and API use. Start with one extra place, monitor the trial metrics and preserve bounded retries.
- Counting manual PRs may suppress new work. Log the cap, reservations and counted PRs when admission stops.
- Repair priority can delay fresh work. Keep repair budgets bounded and deduplicate queue entries by PR.

## Migration Plan

Ship disabled. For a two-slot trial use `max_open_issue_prs: 3` in continuous mode. Verify the [trial measures](../../../docs/ready-pr-slot-analysis.md#what-to-measure-in-a-trial) against the default. Stop normally and remove the setting to roll back. Existing open PRs remain claimed and use normal reconciliation on restart. No database or external service is required.
