# run-telemetry-store Specification

## Purpose

Defines durable local history for parallel runs, progress, costs and timings across factory restarts.

## Design rationale

The writer admits ordinary updates and terminal summaries against separate limits in one FIFO queue. A burst of progress events cannot consume the slots reserved for final summaries, and an accepted summary cannot overtake earlier updates. Readers share immutable snapshots. A shutdown timeout can leave the writer draining, so repository ownership lasts until the writer finishes or the process exits. Releasing the lock early would allow two processes to update the same history.

## Requirements

### Requirement: File-based telemetry per repository
The system SHALL use one writer per factory for shared telemetry under `<stateDir>/dumb-factory/<owner>/<repo>/`, using only the Go standard library. Run history SHALL survive slot reuse, worktree removal and factory restarts.

#### Scenario: Parallel tasks and repeated attempts
- **WHEN** slots run concurrently and one issue is retried
- **THEN** each attempt has a distinct `runs/<run-id>/` with a versioned `run.json` summary and timestamped `events.jsonl`
- **AND** readers see complete snapshots of `state.json` and run summaries, with private directories and files (0700 and 0600 where supported)

#### Scenario: Recovery after interruption
- **WHEN** the factory restarts with a truncated final event, an unfinished run and an unreadable summary
- **THEN** it ignores the incomplete line, flags the unfinished run as interrupted, warns about the bad summary and rebuilds statistics from valid summaries without counting any step twice

#### Scenario: Slow or unavailable telemetry storage
- **WHEN** telemetry writes fail or the bounded queue fills after ownership is established
- **THEN** the factory warns about dropped updates and continues processing issues without waiting on storage

#### Scenario: Final run summary under a full queue
- **WHEN** the ordinary queue is full, storage is blocked and a run sends its terminal summary
- **THEN** the writer accepts it from a bounded reserve that running updates and progress cannot fill, without waiting on storage
- **AND** it is applied after the run's earlier accepted updates, and later running updates or progress for that run are ignored, so it is not resurrected or counted twice

#### Scenario: Terminal reserve also full
- **WHEN** the terminal reserve is full as well
- **THEN** the update is rejected, counted in dropped updates and reported by a warning distinct from ordinary drops
- **AND** the Issue result is unchanged, and a run that stays `running` is marked `interrupted` by the next recovery

#### Scenario: Shutdown with accepted updates
- **WHEN** the writer closes while accepted updates, terminal ones included, are still queued
- **THEN** it attempts every accepted update before it publishes the `stopped` state, and a canceled close leaves the drain to finish later
- **AND** acceptance means queued, not stored: storage failures are counted and do not stop the drain

#### Scenario: Shutdown while the writer is stuck
- **WHEN** the writer has not finished within the shutdown timeout
- **THEN** the factory logs a warning, finishes the worktree cleanup and waits for the writer once more for a fixed time, which a second signal skips or ends
- **AND** if the writer finishes in that time, the `stopped` state is published before the lock is released
- **AND** otherwise the log says that telemetry was cut short, and the process exits without releasing the lock while the writer runs, so the lock ends with the process
- **AND** a restart afterwards recovers unfinished runs as interrupted

#### Scenario: Cross-platform zero-CGO compilation preserved
- **WHEN** building release binaries with `CGO_ENABLED=0` for `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, and `windows/amd64`
- **THEN** all builds succeed without a C compiler

### Requirement: Stage lifecycle and streaming progress recording
The system SHALL record each run's current lifecycle stage (`preparing_worktree`, `coding`, `publishing_pr`, `reviewing`, `fixing`, `waiting_merge`, `archiving`, `completed`, `escalated`, `failed`) and update live progress metadata as headless harnesses emit streaming events.

#### Scenario: Recording step durations and metrics
- **WHEN** a coder or reviewer step finishes
- **THEN** the store records the step's `role`, `provider`, `model`, `round`, `duration_ms`, `num_turns`, `input_tokens`, `output_tokens`, `cost_usd`, `status`, `log_file`, and `summary`

#### Scenario: Correlating built-in stages before configurable workflows
- **WHEN** a single issue returns to review after a fix
- **THEN** step summaries and their events share the same `blueprint_id`, review `stage_id` and `worker_id` with distinct one-based `attempt` values
- **AND** older summaries without these fields remain readable without inventing identifiers

#### Scenario: Live progress updates from headless stream events
- **WHEN** a headless harness emits progress events (`stream-json` for `claude`/`agy` or `--json` JSONL for `codex`)
- **THEN** `dumb-factory` updates the active run's `progress_note` / `current_turn` in the store without corrupting final structured JSON output parsing or per-run transcript logs

### Requirement: Aggregated cost, token, and timing queries
The system SHALL compute summary statistics from the telemetry store grouped by provider/model and time window.

#### Scenario: Aggregating cost and step timing statistics
- **WHEN** the dashboard or CLI queries run statistics
- **THEN** the store returns total runs (succeeded, failed, escalated), total `cost_usd`, total `input_tokens`/`output_tokens`, average duration per step role (`coding`, `reviewing`, `fixing`, `waiting_merge`), and breakdown by `provider` and `model`

#### Scenario: Missing provider metrics
- **WHEN** a provider omits token usage or cost
- **THEN** the missing values remain unknown and aggregates distinguish partial coverage from a measured zero

### Requirement: Factory heartbeat
The single telemetry writer SHALL atomically publish a versioned `state.json` on startup, on state transitions and every 10 seconds while running. It SHALL include the repository, PID, start time, heartbeat timestamp, process status, slot capacity, per-slot activity and optional live dashboard address.

#### Scenario: No worker events
- **WHEN** the factory is idle, waiting for merge or paused with no stage changes
- **THEN** the heartbeat advances independently of worker events and the poll interval, without appending run history or regenerating HTML for timer ticks alone

#### Scenario: Orderly shutdown
- **WHEN** the factory shuts down gracefully
- **THEN** it stops heartbeat updates, drains pending telemetry and attempts to publish a stopped snapshot before releasing the repository lock

#### Scenario: Partial metric coverage
- **WHEN** one invocation reports zero USD and another omits cost
- **THEN** the measured subtotal is zero with one of two samples available, and token coverage is calculated independently

### Requirement: Bounded provider streams and isolated transcripts
The runner SHALL process coder and reviewer streams incrementally with bounded memory and reserve a unique private transcript per invocation.

#### Scenario: Simultaneous invocations
- **WHEN** two repositories start the same issue number and round in the same second under a shared log directory
- **THEN** their transcript paths differ and neither invocation truncates the other's output

#### Scenario: Provider-specific terminal data
- **WHEN** a headless Claude, agy or Codex invocation emits progress before completing
- **THEN** Claude uses its last terminal `type=result` envelope, agy uses the nested payload of `event=result` with success and denied-action checks, and Codex uses its final output file
- **AND** progress alone, a failed process or an invalid final payload cannot authorize publication or approval

#### Scenario: Usage across several Claude results
- **WHEN** one Claude invocation returns several terminal results
- **THEN** the runner SHALL sum tokens, turns and duration, which Claude reports per turn, and SHALL take the cost from the last nonzero running total
- **AND** a token or turn counter missing from any of these results, or a cost missing from the last one, stays unknown

#### Scenario: Large streams and log failures
- **WHEN** a stream exceeds the parser buffer or the transcript sink fails
- **THEN** the runner keeps draining output with bounded memory, warns on storage failure and preserves cancellation
- **AND** an oversized progress record cannot hide a valid later result, while an oversized terminal payload fails validation
- **AND** healthy transcripts preserve raw output including skipped records

#### Scenario: ACP review attempts
- **WHEN** ACP completes, fails or retries a review
- **THEN** history distinguishes transport, version, skill digest, model, effort, logical round, attempt, session, turn, prompt bytes, tool outcomes, permission decisions, elapsed time and failure phase when available
- **AND** the writer counts reported usage once per attempt, keeps unknown values distinct from zero and never treats context occupancy as token spend
- **AND** neither progress nor end_turn alone authorizes approval

### Requirement: Provider pause history
The writer SHALL record sanitized provider transitions and expose the affected slots without counting a shared pause as a completed run.

#### Scenario: Two slots resume
- **WHEN** a provider pauses and later resumes across two slots
- **THEN** each slot retains its run, interrupted stage and logical round, each new invocation has a distinct attempt and wait time is separate from execution time
- **AND** historical pauses remain visible after restart without restoring an active pause

### Requirement: Durable task and step outcomes
The store SHALL keep one outcome per repository, target and work cycle and one per logical stage occurrence. Identify issue targets by issue number and archive targets by kind and milestone or Feature number, or a unique PR binding to that target. Change names are mutable metadata. The writer SHALL preserve cycle identity through retries, resume, restarts and Ready handoffs.

#### Scenario: Recover an archive before any worker starts
- **WHEN** 26 runs fail before recording steps and the archive PR merges on the next run
- **THEN** the store reports one successful task, zero failed tasks and 27 runs without inventing steps

#### Scenario: Update an outcome
- **WHEN** an escalated cycle resumes, runs and its PR merges, then receives a stale failure or repeated success
- **THEN** its single outcome moves from escalated to running to succeeded and stays succeeded

#### Scenario: Archive recovery
- **WHEN** a quota pause changes the referenced set, restart reuses the PR with no change list and conflict repair supplies only PR and branch
- **THEN** all executions retain the original repository and milestone cycle, including costs, even if the change set is empty

#### Scenario: Confirm a Feature archive merge after command exit
- **WHEN** an explicit Feature archive leaves an open PR and later read-only reconciliation verifies its merge
- **THEN** the store marks the same Feature archive cycle succeeded without recording a milestone or launching a repair

### Requirement: Confirm delivery independently of execution
Issue and archive cycles SHALL succeed only on verified PR merge or, for archives only, verified absence of remaining archive work after revalidation. The writer SHALL keep the physical outcome independent and retain the cycle for later transitions after successful intermediate work.

#### Scenario: Ready and repair are intermediate
- **WHEN** a foreground resume marks a PR Ready or conflict repair succeeds while the PR remains open
- **THEN** the successful run leaves the cycle waiting for further work or merge and a later failure can still update it

#### Scenario: Archive becomes unnecessary
- **WHEN** ErrArchiveNotNeeded is followed by confirmation that no archive work remains
- **THEN** the cycle succeeds once with a no-work reason and no fabricated merge, even if the physical run failed

### Requirement: Reconcile delivery after downtime
At startup and periodically under rate limits the factory SHALL query unresolved cycles by bound PR independently of open issue discovery. It SHALL reconcile verified terminal evidence once through the writer without changing physical runs or usage. An archive with an unresolved PR SHALL defer no-work inference until the PR is checked.

#### Scenario: Merge outside the factory
- **WHEN** a foreground Ready process ends or monitoring is interrupted and GitHub later confirms the issue or archive PR merged
- **THEN** the cycle succeeds at the confirmed merge time with reason merged even if no archive changes remain

#### Scenario: Closed without merge
- **WHEN** the current PR closed without merge during downtime
- **THEN** the cycle leaves waiting and records failure at closure without inventing a merge

#### Scenario: Unavailable or stale evidence
- **WHEN** lookup fails, is rate limited or returns evidence for a superseded PR
- **THEN** the cycle remains unchanged and eligible for a later check

### Requirement: Separate cycles and rounds
The store SHALL keep independent work cycles and intentional review rounds distinct from retries.

#### Scenario: Another archive on the same milestone
- **WHEN** a merged archive leaves verified remaining changes and a fresh run starts for them on the same branch
- **THEN** a new cycle opens before PR creation and its failure remains visible alongside the previous success

#### Scenario: Independent work
- **WHEN** a completed issue reopens for new work or a new independent cycle explicitly starts
- **THEN** both cycles retain separate outcomes

#### Scenario: Review retries
- **WHEN** review round one succeeds on its third execution across restarts and round two succeeds on its first
- **THEN** the store counts two successful logical reviews and four executions

### Requirement: Preserve usage during grouping
The store SHALL retain physical run counts and sum every distinct execution once across outcomes, days, providers, models and roles. It SHALL preserve host exclusions for cost and tokens and report measurement coverage.

#### Scenario: Repeat a successful execution
- **WHEN** two successful executions of one occurrence cost $1 and $2 and the second summary is delivered twice
- **THEN** one successful occurrence costs $3 across two measured executions

#### Scenario: Partial coverage
- **WHEN** a failed worker consumes 100 input tokens and the successful retry reports no usage
- **THEN** input totals show 100 measured on one of two eligible executions

### Requirement: Rebuild legacy groups
Within a repository the store SHALL use issue number or unique archive evidence from PR URL, an exact milestone or Feature archive branch, or a scoped milestone or Feature number. The store SHALL keep the archive target kinds separate when their numbers match. It SHALL use milestone title and canonical change set only as a fallback, mark inferred groups and isolate ambiguous runs without rewriting history.

#### Scenario: Shared legacy archive branch
- **WHEN** two legacy archive PR URLs differ but share a milestone branch
- **THEN** each PR retains a separate cycle and branch-only records with multiple candidates stay isolated

#### Scenario: Legacy repair
- **WHEN** an archive repair without changes matches one archive by PR or exact branch
- **THEN** both runs share the inferred cycle and a successful repair alone cannot complete it

#### Scenario: Legacy completion
- **WHEN** historical evidence confirms merge for one cycle, Ready on an open PR for another and only generic run success for a third
- **THEN** their outcomes are succeeded, waiting and unknown respectively until stronger evidence arrives

#### Scenario: Unidentified targets
- **WHEN** two legacy archive runs lack reliable PR, branch and milestone identity
- **THEN** the runs remain separate after restart

### Requirement: Delivery timing and retry attribution
The writer SHALL retain observed claim, worker start and stop, verified approval, Ready, human review, merge and closure times with PR identity and head when available. It SHALL distinguish worker activity, quota pauses and elapsed Ready waits across handoffs. Each retry SHALL carry a bounded reason code and stage when known. Unknown causes and times SHALL remain unknown.

#### Scenario: Retry without timing evidence
- **WHEN** a retry lacks a known cause or start time
- **THEN** the writer leaves those fields unknown

#### Scenario: Recovery before worker start
- **WHEN** preparation fails before a worker starts and a later run succeeds
- **THEN** the failed run retains the preparation failure category without fabricated worker usage or raw error text

### Requirement: Verified human reviews
The collector SHALL count only submitted reviews from explicitly configured human-only logins, excluding shared and automated identities. It SHALL rate-limit paginated reads and preserve unknown attribution when evidence is insufficient.

#### Scenario: Shared identity
- **WHEN** a review comes from a shared factory login or no human-only logins are configured
- **THEN** the account type alone cannot establish a human review time

#### Scenario: Human review attribution
- **WHEN** a PR has an automated review and a verified human submission on the current head
- **THEN** only the human submission contributes its submitted time and uncertain authorship stays unknown

### Requirement: Ready wait intervals
The store SHALL exclude active repair intervals from Ready waits and invalidate approval when the PR head changes.

#### Scenario: Repair a waiting PR
- **WHEN** a Ready PR waits ten minutes, returns for repair under a new head, then waits five minutes before merge
- **THEN** the report shows fifteen minutes of Ready wait, excludes repair time from that wait and invalidates the old approval for the new head

### Requirement: Measured usage by task and PR
The store SHALL aggregate measured cost, input, output, cache read, cache write and reasoning tokens independently with measured and eligible counts per metric. It SHALL preserve provider semantics, use only known baselines for cumulative deltas and count each execution once per grouping. PR totals SHALL use repository and PR number and distinguish confirmed merges from other outcomes.

#### Scenario: Included token categories
- **WHEN** a provider reports 100 input including 60 cached reads and 40 output including 15 reasoning tokens
- **THEN** input remains 100 and output remains 40 with separate counts of 60 and 15 and unknown cache writes

#### Scenario: Cache reads reported beside input
- **WHEN** an Antigravity headless result reports 38176 input, 68596 cache read, 1191 output and 112 thinking tokens
- **THEN** input is 106772, cache read is 68596, output remains 1191 with 112 reasoning tokens and absent or invalid counters stay unknown

#### Scenario: Cumulative session
- **WHEN** successive readings for a resumed session move from a known baseline of 100 to 130 and then 150
- **THEN** the interval contributes 50 and a missing baseline or unexplained reset leaves that interval unknown

#### Scenario: Multiple PRs
- **WHEN** a cycle spends $1 on each of two PRs and $2 without a known PR association
- **THEN** each PR shows $1, the unattributed amount remains visible and the cycle shows $4

#### Scenario: Failed execution
- **WHEN** a started coder or reviewer execution reports usage and then ends with a quota limit, parse error, non-zero exit, timeout or failed commit
- **THEN** its failed step keeps the reported tokens, cost, turns and log file, counts once per attempt including attempts repeated after a quota pause, and leaves unreported values unknown

### Requirement: Associate publication attempts with tags
The collector SHALL require verified workflow and trigger identity and a valid tag. Attempts without evidence SHALL remain unassigned with partial coverage.

#### Scenario: Historical milestone run
- **WHEN** a milestone run has display_title Release and head_branch main without tag evidence
- **THEN** neither failure nor recovery is attributed to a version even when its SHA matches a published release

### Requirement: Reconcile release publication by tag
The store SHALL keep one outcome per repository and exact release tag. A published non-draft GitHub Release SHALL establish publication. A failed or timed-out publication attempt SHALL establish failure only when it is the latest relevant attempt, publication is confirmed absent and lookup coverage is sufficient. The store SHALL deduplicate Actions attempts by repository, run ID and attempt number and preserve earlier failures separately from task and step totals.

#### Scenario: Recover across triggers
- **WHEN** a marked milestone publication fails, a rerun fails and a marked tag push publishes the same version
- **THEN** the report counts one published version, zero failed versions and three attempts, including two failures, even after replay

#### Scenario: Retry after publication
- **WHEN** a later attempt fails for a tag with an existing published release
- **THEN** the version stays published and its history shows the failed attempt

#### Scenario: Unpublished draft
- **WHEN** complete observations show only a draft and a latest confirmed publication failure for its tag
- **THEN** the version counts as failed and a subsequent active retry moves it to in progress

#### Scenario: Missing evidence
- **WHEN** a run lacks a reliable tag association, is skipped or cancelled, or succeeds without confirmed publication
- **THEN** that observation alone contributes neither a published nor a failed version

### Requirement: Observe active work before completion
The writer SHALL publish an in-progress execution at start with cycle, run, stage, attempt, start time, workflow, slot, issue title, effective provider, model, review round and bounded progress when available. It SHALL reconcile updates and completion by execution identity, distinguish pending usage from measured zero and preserve interrupted work across restart.

#### Scenario: An active second round
- **WHEN** round two starts after a fix and reports interim usage before the final total
- **THEN** the snapshot shows round two immediately, and completion replaces its interim counters exactly once without adding another execution

#### Scenario: Interrupted work
- **WHEN** the process stops during an execution and the task resumes on a different slot
- **THEN** the previous execution remains interrupted with its observed usage and the new execution continues the same cycle

### Requirement: Retain observed workflow and review history
The store SHALL record ordered stage transitions with timestamps, occurrence identity, outcome and known reason. It SHALL preserve verified Ready evidence and observed CI results by PR head independently of merge monitoring. It SHALL count the same round and head once across runs of a task.

#### Scenario: Review evidence in ordinary and resumed runs
- **WHEN** the store records a review round in an ordinary or resumed run
- **THEN** it SHALL retain the reviewed head, verdict, fix commit, reviewer, timing, measured usage, published review link and counts of findings by severity and distinct affected files where available
- **AND** a resumed run SHALL record a verdict only after accepting it

#### Scenario: Interrupted review is resumed
- **WHEN** a run stops during a review and two resumed runs continue it on the same head
- **THEN** the task has one round that starts in the first run, includes the executions of all three runs and has the verdict that the last run accepted

#### Scenario: Verdict carried into a resumed run
- **WHEN** a resumed run fixes a round whose verdict an earlier run recorded
- **THEN** the round keeps the time of that verdict, and the time stays unknown when no earlier run recorded it

#### Scenario: Review returns after a fix
- **WHEN** round one requests two changes in one file, a fix is pushed and round two starts
- **THEN** both rounds remain visible with the fix linking their heads, one round requesting changes and no approval or CI success carried across heads

#### Scenario: Incomplete observations
- **WHEN** monitoring starts without proof of a Ready transition or CI conclusion
- **THEN** the store records merge monitoring without inventing timestamps, approvals or passed checks

### Requirement: Availability and freshness
Snapshots SHALL distinguish provider pause reason codes, affected work, next attempt and known reset time from availability of other configured providers. They SHALL distinguish the last material data change from a successful poll or heartbeat.

#### Scenario: Paused provider
- **WHEN** one provider is quota paused, another is confirmed available and a third has no evidence
- **THEN** the snapshot identifies waiting slots and distinguishes available from unknown without treating a pause as a task failure

#### Scenario: Unchanged poll
- **WHEN** a client successfully polls the same snapshot again
- **THEN** its last check advances while the last data change stays fixed

### Requirement: Factory folder and day summary
`state.json` SHALL include the folder in which the factory runs and a summary of the current UTC day with its date, runs by outcome and cost with coverage. The fields SHALL be optional for readers, and the schema version SHALL stay unchanged.

#### Scenario: Idle factory at midnight UTC
- **WHEN** the UTC day changes while the factory is idle
- **THEN** the next heartbeat publishes a summary of the new day without runs

#### Scenario: Unknown cost
- **WHEN** no step of the day reports a cost
- **THEN** the summary marks the cost as unmeasured instead of zero

#### Scenario: Restart during the day
- **WHEN** the factory restarts
- **THEN** the summary includes the runs recorded earlier on the same UTC day

#### Scenario: Older reader
- **WHEN** an older factory reads the state file after losing the repository lock
- **THEN** it reports the owner's status as before

### Requirement: Draining status
From the first shutdown signal until the workers stop, the writer SHALL publish the process status `draining` in `state.json` and in snapshots, with the slots that are still busy. Heartbeats SHALL continue during that time.

#### Scenario: Agent finishes during shutdown
- **WHEN** one of two running agents finishes after the first signal
- **THEN** its step keeps its own outcome, its slot becomes free after delivery and the other slot stays busy

#### Scenario: Work stopped by the shutdown
- **WHEN** a run ends because no further turn was admitted
- **THEN** its record distinguishes this from a failure and from a crash

#### Scenario: Second factory during a drain
- **WHEN** another factory starts for the same repository while the first one is draining
- **THEN** it reports the draining factory as the live owner and exits

### Requirement: Daily records
The writer SHALL keep one versioned file with a record per UTC day for at most the newest 90 days that have data. It SHALL replace the file atomically once a minute, also without changes, and at stop, and SHALL repeat a failed write. The file SHALL say when it was written and whether the last write of the task records succeeded. It SHALL hold agent usage by provider, model and role on the day each step finished, including release archives and unfinished or failed tasks.

#### Scenario: Long-running repository
- **WHEN** a factory has worked every day for 200 days
- **THEN** the file holds the last 90 days and every run record is still present

#### Scenario: Release archive
- **WHEN** a release archive costs $2 and finishes today
- **THEN** today's agent usage includes the $2

#### Scenario: Damaged file
- **WHEN** the file cannot be decoded at start
- **THEN** the factory logs a warning, rebuilds agent usage from the run records and starts slot time and limit use again

### Requirement: Order of writes
If the daily records are more than a minute old, and always at start and at stop, the writer SHALL write changed task records first, then the daily records, then `state.json`. A failed write SHALL NOT hold back `state.json` or affect delivery. If the previous `heartbeat_at` is more than 5 minutes later than the daily records at start, the writer SHALL mark the UTC days between the two times as incomplete.

#### Scenario: Normal stop
- **WHEN** a factory stops and all writes succeed
- **THEN** the daily records confirm the last task records and are not older than 5 minutes compared with the last heartbeat

#### Scenario: Failed last write
- **WHEN** the last write of the task records before a stop fails and the write of the daily records succeeds
- **THEN** the daily records say that the task records were not written

#### Scenario: Return after a rollback
- **WHEN** an older version works from Tuesday to Thursday and a version with daily records starts on Friday
- **THEN** tasks and agent usage include the work of the older version, and the days from the last daily record to Thursday are marked as incomplete

### Requirement: Slot time
In continuous mode the writer SHALL use monotonic time for factory running time and slot time by UTC hour. Slot states SHALL match the hub overview (working, waiting for merge, paused or free). The writer SHALL omit empty hours and states. Downtime and gaps over one minute SHALL NOT count. Free slots SHALL NOT count after a stop signal or slot quarantine. `--once` and standalone `resume` SHALL add no running time or slot time.

#### Scenario: Clock correction during a provider pause
- **WHEN** the clock moves back past startup during a pause and the provider recovers
- **THEN** the next 30 seconds of work count as working time and the recorded pause keeps its original UTC hour

#### Scenario: Crash
- **WHEN** a factory is killed, a separate `resume` runs, and the factory starts again three hours later
- **THEN** the three hours add no slot time and about one minute before the crash can be missing

#### Scenario: Midnight
- **WHEN** a slot works from 23:50 to 00:20 UTC
- **THEN** hour 23 of the first day has 10 minutes of working time and hour 0 of the second day has 20 minutes

#### Scenario: Hour boundary
- **WHEN** a slot works from 14:59:50 to 15:00:20 UTC
- **THEN** hour 14 has 10 seconds of working time and hour 15 has 20 seconds

#### Scenario: Stop signal
- **WHEN** a factory with two slots receives a stop signal and one agent works for 5 more minutes
- **THEN** the hours crossed during the drain add a total of 5 minutes of working time and no free time

### Requirement: Reasons for free slots
The writer SHALL add free slot time to the first reason that applies: provider pause, pull request limit, blocked by a Ready pull request that this factory watches, unknown, blocked by other issues or no eligible task. Whether a watched pull request is a Draft SHALL come from the latest snapshot that its watcher has read. If a task waits for a pull request without a snapshot since the start, the task SHALL count as unknown. Recording the reason SHALL NOT cause a GitHub request or delay dispatch.

#### Scenario: Blocked by an open pull request
- **WHEN** the only waiting task is blocked by an issue whose Ready pull request this factory watches
- **THEN** the free slots have the reason `blocked_by_merge`

#### Scenario: Blocked by a Draft
- **WHEN** the only waiting task is blocked by an issue whose pull request is a Draft
- **THEN** the free slots have the reason `blocked`

#### Scenario: Returned to Draft
- **WHEN** a person returns the watched pull request to Draft and its watcher reads it before the next discovery
- **THEN** the free slots have the reason `blocked` after that discovery

#### Scenario: No snapshot after a start
- **WHEN** the only waiting task is blocked by a watched pull request that the factory has not read since its start
- **THEN** the free slots have the reason `unknown`

#### Scenario: Incomplete data
- **WHEN** discovery fails, or the blockers of the only waiting task cannot be read
- **THEN** the free slots have the reason `unknown`

### Requirement: Observed limit use
For each provider, model group and window the writer SHALL add to the day of a reading the points by which the reading exceeds the highest share already seen in that window. The first reading of a day SHALL add nothing. A window SHALL be new only when its reset time is more than one hour later than before. The writer SHALL NOT start an additional read.

#### Scenario: Reading falls and rises
- **WHEN** the readings of one window on one day are 10%, 30%, 29% and 30%
- **THEN** the day has 20 points

#### Scenario: Shifted reset time
- **WHEN** the reset time moves by two minutes and the share stays at 30%
- **THEN** no points are added

#### Scenario: Factory was stopped
- **WHEN** the last reading was 10% on Monday and the next readings are 40% and 45% on Thursday
- **THEN** Thursday has 5 points

### Requirement: Start of a new window
A new window SHALL count from zero only if an earlier reading that counts for the same UTC day had the reset time of the window before. Otherwise its first reading SHALL only set the starting share and add nothing.

#### Scenario: Reset during the day
- **WHEN** the readings of one day are 10% and 60%, both with the reset time of their window, and after the reset 20% with a new reset time
- **THEN** the day has 70 points

#### Scenario: Reset on the day before
- **WHEN** a weekly window resets on Monday at 23:00 UTC, Tuesday's first reading is 15% without a reset time, and the second is 15% with the new reset time
- **THEN** Tuesday has 0 points

### Requirement: Readings that count
Only readings with a used share SHALL count. A reading whose request starts and ends on different UTC days SHALL only update the highest share of its window and SHALL count for neither day. A day with fewer than two readings that count SHALL be unknown.

#### Scenario: Request over midnight
- **WHEN** the last reading of Monday is 30%, a request from 23:59:50 to 00:00:05 returns 34%, and Tuesday's readings are 35% and 37%
- **THEN** the request adds nothing to Monday, and Tuesday has 2 points

#### Scenario: Reading without a used share
- **WHEN** a day has one reading of 30% and one with only a reset time
- **THEN** the use of the day is unknown

### Requirement: Command time of agents
For providers that report the start and end of a command, a step SHALL store the observed time in test, check and other commands and the number of test commands. Both SHALL be paired by call ID. Each moment SHALL count once, in the first category that applies. An unpaired or unreadable event SHALL add no time and SHALL mark the step as partial. A step without any command event SHALL have a measured zero. The command text SHALL NOT be stored. For other providers the values SHALL be unknown.

#### Scenario: Parallel commands
- **WHEN** two test commands run at the same time for 60 seconds
- **THEN** the step has 60 seconds of test time and two test commands

#### Scenario: Test and check overlap
- **WHEN** a test runs from second 0 to 60 and a lint command from second 30 to 90
- **THEN** the step has 60 seconds of test time and 30 seconds of check time

#### Scenario: Background command
- **WHEN** a test command returns to the agent after 2 seconds and continues in the background
- **THEN** it adds 2 seconds of test time

#### Scenario: Agent stopped during a test
- **WHEN** a step ends while a test command runs
- **THEN** that command adds no time and the step's command time is partial

#### Scenario: No command used
- **WHEN** a provider that reports commands finishes a step without one
- **THEN** the command time is zero and the step is complete

#### Scenario: Provider without command events
- **WHEN** a provider never reports command events
- **THEN** the command time is unknown and not zero

### Requirement: Change size
After publication and after each push the factory SHALL record the added and deleted lines between the merge base and the published head, grouped into code, tests, test data, documentation and other files, together with both commits. A renamed file SHALL count only its changed lines, under its new path. The size of a task SHALL be the record of the merged head and otherwise unknown. A failed count SHALL NOT affect delivery.

#### Scenario: Fixtures override test names
- **WHEN** a change edits `tests/testdata/example_test.go` and `docs/__fixtures__/README.md`
- **THEN** both files count as test data

#### Scenario: Fixture and snapshot directories at any depth
- **WHEN** a change edits `tests/Fixtures/trace.ts`, `docs/fixtures/readme.md`, `src/__SNAPSHOTS__/App.test.tsx.snap` and `fixtures/multi/Lib.Tests/Lib.Tests.csproj`
- **THEN** all four files count as test data

#### Scenario: Directory names match in full
- **WHEN** a change edits `myfixtures/trace.ts` and `src/__snapshots__old/App.snap`
- **THEN** the first file counts as code and the second as other

#### Scenario: .NET projects in test directories
- **WHEN** a change edits `tests/App.csproj`, `Lib.Tests/Lib.fsproj`, `spec/App.vbproj` and `src/App.Tests.csproj`
- **THEN** the first three files count as tests and the last counts as other

#### Scenario: Test directory
- **WHEN** a change edits `tests/helper.go`, `tests/output.golden` and `tests/readme.md`
- **THEN** the source counts as tests and the other two files count as test data

#### Scenario: No test data changed
- **WHEN** a measurement finds no changes to test data
- **THEN** the size includes `test_data` with zero additions and deletions

#### Scenario: Fix after review
- **WHEN** a fix is pushed after the first review and its head is merged
- **THEN** the task has the size of the fixed head

#### Scenario: Push from outside
- **WHEN** a person pushes another commit and it is merged
- **THEN** the size of the task is unknown

#### Scenario: Binary file
- **WHEN** a change contains a binary file
- **THEN** the file adds no lines

### Requirement: Merged head and limit pauses
Merge evidence SHALL name the merged head when GitHub reports it, also when the merge is found after downtime. A run SHALL store each provider pause of its task with start and end, also when a stop ends the pause. A pause without an end, or a run of a version without this record, SHALL leave the pause time unknown.

#### Scenario: Stop during a pause
- **WHEN** a task waits 20 minutes for a paused provider and the factory stops
- **THEN** the run holds a pause of 20 minutes

#### Scenario: Merge during downtime
- **WHEN** a pull request is merged while the factory is stopped and the next start finds the merge
- **THEN** the evidence names the merge time and the merged head

### Requirement: Task records
The writer SHALL store one versioned record per issue task that ended in the last 90 days and is neither active nor waiting, grouped as in the dashboard. It SHALL rebuild the whole file at start and when its content changes, and SHALL repeat a failed write.

#### Scenario: First start of a new version
- **WHEN** a factory with existing runs starts for the first time with task records
- **THEN** the finished tasks of the last 90 days have records, and values that were not measured are unknown

#### Scenario: Ready and still open
- **WHEN** a `resume` ends with a Ready pull request that is not merged
- **THEN** the task has no record

#### Scenario: Resumed task
- **WHEN** a task that ended without a merge is resumed
- **THEN** its record disappears until the task ends again

#### Scenario: Merge found later
- **WHEN** a task failed with an open pull request and the reconciliation later finds its merge
- **THEN** the task's only record shows the merge and its time

#### Scenario: Failed write
- **WHEN** a write fails and the next one succeeds
- **THEN** the file holds all current records

### Requirement: Content of a task record
A record SHALL hold identity, outcome, times, phases, usage, review rounds as counted on the task page, conflicts, CI results after Ready, escalations, command time, change size and whether the dashboard still lists the task. It SHALL contain no log path, agent text or comment body.

#### Scenario: Round without a reviewer
- **WHEN** a second round is recorded, the factory stops before its reviewer starts, and the pull request is merged later
- **THEN** the record has two rounds, as on the task page

#### Scenario: Task beyond the dashboard's history
- **WHEN** newer tasks have pushed a task out of the dashboard's history
- **THEN** its record stays and says that the dashboard no longer lists it

### Requirement: Human-wait intervals
The factory SHALL store each known human wait's UTC start, end and reason in `tasks.json`. Agent work, CI, recorded provider pauses and factory retries SHALL take precedence. Known intervals SHALL NOT overlap. The record SHALL distinguish zero human wait from an unknown wait and store the outer UTC bounds of each unknown wait when both are known.

#### Scenario: Known wait with an overlapping pause
- **WHEN** a human-wait interval contains a recorded provider pause
- **THEN** the record holds the UTC endpoints and reason of each remaining part of the wait and omits the pause from those intervals

### Requirement: Human wait after Ready
Each confirmed wait after Ready SHALL use its own head. The wait that ends in a merge SHALL use the merged head. At the start, the factory SHALL use the same run's last CI result for that head, if any. If it is `passed`, the whole wait SHALL count as merge wait with zero CI time. Otherwise merge wait SHALL run from the first pass that run records during the wait to its end. A merge wait without a recorded owner SHALL count as human wait.

#### Scenario: Conflict after CI passes
- **WHEN** a PR becomes Ready at 20:00 UTC, CI passes at 20:05 and a conflict repair runs from 08:00 to 08:40 the next day
- **AND** the PR is Ready again at 08:40, the new head passes CI at 08:45 and the PR merges at 09:00 with no owner recorded
- **THEN** the record counts 20:05–08:00 and 08:45–09:00 as human waits without a recorded owner

#### Scenario: Ready again on the same head
- **WHEN** one run records a CI pass, starts a conflict repair and resumes waiting on the same head at 08:40 UTC
- **AND** the PR merges at 09:00 UTC without another CI observation
- **THEN** the new wait has zero CI time and 20 minutes of human wait

### Requirement: Human wait without a confirmed CI pass
Without a pass, human wait SHALL be zero only if the run that confirmed the start records the repair that ends the wait and its last CI result for that head is `failed` or, for a conflict repair, `pending`. Otherwise, including an unconfirmed start or a restart before the first pass, human wait SHALL be unknown. Its bounds SHALL run from the last `pending` or `failed` observation for that head during the wait (or the confirmed start if none) to the end of the wait.

#### Scenario: Failed CI before a fix
- **WHEN** one run records Ready, a CI failure as the only result for that head and the start of a fix ten minutes after Ready
- **THEN** the record counts ten minutes after Ready and zero human wait for that interval

#### Scenario: Conflict while CI is pending
- **WHEN** one run records Ready, `pending` for that head and the start of a conflict repair with no other CI result
- **THEN** the record counts zero human wait before the repair

#### Scenario: Restart before CI passes
- **WHEN** a run records Ready and the first CI observation for that head is a pass after a restart
- **THEN** the record keeps the elapsed After Ready time and marks human wait unknown within the UTC bounds of that wait

#### Scenario: Merge during downtime after pending CI
- **WHEN** a run records Ready at 20:00 UTC and `pending` at 20:02, then the factory stops at 20:03
- **AND** CI passes at 20:05 and the same head merges at 09:00 UTC the next day before the factory restarts
- **AND** reconciliation finds the merge
- **THEN** the record counts 13 hours after Ready and marks human wait unknown from 20:02 to 09:00 UTC

#### Scenario: No CI observation
- **WHEN** the factory records Ready but has no CI observation for the merged head
- **THEN** the record marks human wait unknown between Ready and merge

### Requirement: Draft observed after Ready
When the watcher sees a Draft outside a factory repair, the factory SHALL apply the Ready rules up to that observation. It SHALL mark human wait unknown from the observation to the next confirmed Ready start, or to merge or closure if there is no such start. It SHALL store those UTC bounds. A return to Draft during a factory repair SHALL count as factory work.

#### Scenario: Draft outside a repair
- **WHEN** one run records Ready at 20:00 UTC, a CI pass at 20:05 and a Draft without a hold outside repair at 21:00
- **AND** a person makes the same head Ready and merges it at 09:00 UTC the next day
- **THEN** the record counts 55 minutes of human wait from 20:05 to 21:00 and marks human wait unknown from 21:00 to 09:00 UTC

#### Scenario: Repair in Draft
- **WHEN** the factory returns a pull request to Draft to repair it
- **THEN** the repair adds no human wait

### Requirement: Human wait after escalation
Time in Other from the end of a run escalated to a person to the start of the next run of the same task SHALL count as human wait. Without a next run, the wait SHALL be unknown. Its outer bounds SHALL be the run end and the merge or closure time when known.

#### Scenario: Escalation followed by a resume
- **WHEN** a run ends in escalation to a person and a later run resumes the task
- **THEN** the part of that gap in Other is a human wait and the later run's retry and repair time adds no human wait

#### Scenario: Escalation without a next run
- **WHEN** an escalated run ends at 21:00 UTC and reconciliation finds a merge at 08:00 UTC the next day with no intervening run
- **THEN** the record marks the escalation wait unknown with outer bounds of 21:00 and 08:00 UTC
