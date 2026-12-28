# run-telemetry-store Specification

## Purpose

Defines durable local history for parallel runs, progress, costs and timings across factory restarts.

## Design rationale

The writer admits ordinary updates and terminal summaries against separate limits in one FIFO queue. A burst of progress events cannot consume the slots reserved for final summaries, and an accepted summary cannot overtake earlier updates. Readers share immutable snapshots. A shutdown timeout can leave the writer draining, so repository ownership must outlive the writer. Releasing the lock early would allow two processes to update the same history.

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
- **THEN** shutdown stays bounded and logs a warning, and the repository lock is not released until the writer has finished and the worktree cleanup is done
- **AND** a process that stays alive releases the lock from a single background waiter, and a restart afterwards recovers unfinished runs as interrupted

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
The store SHALL count one current outcome per repository, target and work cycle and one per logical stage occurrence within that cycle. Issue targets SHALL use issue number. Archive targets SHALL use milestone number or a unique PR binding to that milestone. Change names are mutable metadata. The writer SHALL preserve cycle identity through retries, resume, restarts and Ready handoffs.

#### Scenario: Recover an archive before any worker starts
- **WHEN** 26 runs fail before recording steps and the archive PR merges on the next run
- **THEN** the store reports one successful task, zero failed tasks and 27 runs without inventing steps

#### Scenario: Update an outcome
- **WHEN** an escalated cycle resumes, runs and its PR merges, then receives a stale failure or repeated success
- **THEN** its single outcome moves from escalated to running to succeeded and stays succeeded

#### Scenario: Archive recovery
- **WHEN** a quota pause changes the referenced set, restart reuses the PR with no change list and conflict repair supplies only PR and branch
- **THEN** all executions retain the original repository and milestone cycle, including costs, even if the change set is empty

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
Within a repository the store SHALL use issue number or unique archive evidence from PR URL, exact spec/archive-milestone-<M> branch or milestone number. It SHALL use milestone title and canonical change set only as a fallback, mark inferred groups and isolate ambiguous runs without rewriting history.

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
The store SHALL record ordered stage transitions with timestamps, occurrence identity, outcome and known reason. It SHALL preserve verified Ready evidence and observed CI results by PR head independently of merge monitoring. For each review round it SHALL retain the reviewed head, verdict, fix commit, reviewer, timing, measured usage, published review link and counts of findings by severity and distinct affected files where available.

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
