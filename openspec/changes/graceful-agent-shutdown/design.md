# Design

## Context

`main.go` and `resume_cli.go` create one signal context. It cancels scheduling, agent processes and host commands together. Uncommitted edits stay in a retained worktree and commits stay on a local branch, but the interrupted turn is lost and no pull request claims the issue, so the next start pays for the work again.

An open pull request already claims its issue. Drafts, review records and explicit resume already survive a restart. Delivering a finished turn to GitHub therefore replaces most of the local recovery store that an earlier version of this change proposed.

## Goals / Non-Goals

Let every admitted turn finish and deliver its result. Keep human merge control. Keep existing time limits. Automatic continuation after restart, recovery commands and service installation are out of scope.

## Decisions

- **Two contexts.** One controller per factory or foreground resume owns a scheduling context and an execution context. The first signal closes admission and cancels scheduling. The second cancels execution. The controller lives in its own package and is passed explicitly or through the context. Trace and round values stay on the execution context.
- **Turn admission.** Every agent turn asks the controller for admission immediately before it starts. This covers headless runs, each ACP prompt including prompts in an open session, retries, and calls outside `providerGate.invoke`. Admission and the first signal are serialized by one lock that is never held during a wait or I/O. A refused turn returns a typed stopped-by-shutdown result. It is no provider failure, starts no cooldown and uses no review, conflict or CI repair budget.
- **Waits.** Merge monitoring, quota pauses, discovery, poll intervals and retry delays end on the first signal. Host commands that belong to an admitted turn or its delivery use the execution context.
- **Time limits.** A draining turn keeps its normal limit, such as `coder_timeout`. Draining ends without a second signal unless an agent ignores its limit, and no timer needs to be disarmed.
- **Delivery before exit.** After a turn ends the host performs its usual validation and the writes that belong to that turn, then stops before the next turn.

| Finished turn | Delivered before exit | Next step |
| --- | --- | --- |
| Implementation, reviewer configured | Push, Draft PR, labels and a round 1 review record | `resume --pr` |
| Implementation, no reviewer | Push and PR, as in normal operation | Human review |
| Review requesting changes | Verdict record and comment | `resume --pr` starts the fix |
| Review approving | Verdict record, comment and, if the PR is still current and clean, Ready | Human merge |
| Review fix | Commit and push with their record | `resume --pr` starts the next review |
| Conflict or CI repair | Commit, push and Draft state as in normal operation, plus a review record when a review must follow | `resume --pr` |
| OpenSpec archive | Push and archive PR | The next start finds the PR |

- **Undelivered results.** A failed turn, a refused publication or a conflict with `main` that needs a repair turn stops delivery. Existing protections keep uncommitted edits in the worktree and commits on their local branch. The factory logs the path or branch. The issue stays eligible and the next start can pick it up again.
- **Review record for an unreviewed Draft.** Resume refuses a Draft without a record or a hold label. The review phase for round 1 with the published head and no effects already describes this state, and `DecideResume` answers it with a review. Save it before the slot is released. If it cannot be saved, report that the Draft needs manual handling. The same applies to loops created after a conflict or CI repair, which have no checkpoint today.
- **Process groups.** On Linux and macOS start agents and the host commands of delivery in their own process group. On Windows use a new console process group and the job object helper in `internal/hostcmd`. A forced stop terminates the whole group or job. The helper assigns the job after the start, so a child that starts a process at once can escape it. This gap and Unix descendants that leave the group are accepted in this release.
- **Status.** `state.json` gets the process status `draining`. The heartbeat, live dashboard and telemetry writer keep running until the workers stop. The duplicate launch check and the hub must treat `draining` as a live factory. The hub shows it as `stopping`.
- **Exit codes.** A drain without operational failure exits 0. An operational failure or a second signal exits 1. A foreground resume that stops before verified Ready exits 1.

## Risks / Trade-offs

- A drain can take as long as the longest remaining turn plus its delivery. The log and the dashboard show what is still running, and a second signal ends it.
- A forced stop or a crash still loses the running turn. Its files are kept as today and need manual handling.
- Each task lands separately. Until task 3.1 the first signal keeps cancelling execution, so `main` stays usable between the tasks.
- `TimeoutStopSec=2s` or a signal to the whole service group defeats draining. Document `KillMode=mixed` with a sufficient `TimeoutStopSec`.

## Deferred work

Review these after 0.0.11 is published:

- A durable store of pending results with stable IDs, and `recover` commands to acknowledge, requeue or clear them.
- Quarantine of worktrees left by a crash or a forced stop, including writers that escaped their process group.
- Automatic continuation of a Draft after restart instead of an explicit `resume`.
- Publishing a finished result that conflicts with `main`.
- Waiting for a turn beyond its normal time limit.
