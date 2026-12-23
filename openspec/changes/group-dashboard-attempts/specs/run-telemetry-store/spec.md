## ADDED Requirements

### Requirement: Durable task and step outcomes
The store SHALL count one current outcome per repository, target and work cycle and one per logical stage occurrence within that cycle. Issue targets SHALL use issue number. Archive targets SHALL use milestone number and a sorted distinct set of change names. The writer SHALL preserve cycle identity through retries, resume, restarts and Ready handoffs.

#### Scenario: Recover an archive before any worker starts
- **WHEN** 26 runs fail before recording steps and a retry archives the same changes in a different order successfully
- **THEN** the store reports one successful task, zero failed tasks and 27 runs without inventing steps

#### Scenario: Update an outcome
- **WHEN** an escalated cycle resumes, runs and succeeds, then receives a stale failure or repeated success
- **THEN** its single outcome moves from escalated to running to succeeded and stays succeeded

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
The store SHALL infer legacy cycles from repository and issue number or milestone title and canonical change set, mark inferred groups and isolate runs lacking reliable keys without rewriting history.

#### Scenario: Unidentified targets
- **WHEN** two legacy archive runs lack milestone identity
- **THEN** the runs remain separate after restart

### Requirement: Delivery timing and retry attribution
The writer SHALL retain observed claim, worker start and stop, verified approval, Ready, human review, merge and closure times with PR identity and head when available. It SHALL distinguish worker activity, quota pauses and elapsed Ready waits across handoffs. Each retry SHALL carry a bounded reason code and stage when known. Unknown causes and times SHALL remain unknown.

#### Scenario: Repair a waiting PR
- **WHEN** a Ready PR waits ten minutes, returns for repair under a new head, then waits five minutes before merge
- **THEN** the report shows fifteen minutes of Ready wait, excludes repair time from that wait and invalidates the old approval for the new head

#### Scenario: Recovery before worker start
- **WHEN** preparation fails before a worker starts and a later run succeeds
- **THEN** the failed run retains the preparation failure category without fabricated worker usage or raw error text

### Requirement: Measured usage by task and PR
The store SHALL aggregate measured cost, input, output, cache read, cache write and reasoning tokens independently with measured and eligible counts per metric. It SHALL preserve provider semantics, use only known baselines for cumulative deltas and count each execution once per grouping. PR totals SHALL use repository and PR number and distinguish confirmed merges from other outcomes.

#### Scenario: Included token categories
- **WHEN** a provider reports 100 input including 60 cached reads and 40 output including 15 reasoning tokens
- **THEN** input remains 100 and output remains 40 with separate counts of 60 and 15 and unknown cache writes

#### Scenario: Cumulative session
- **WHEN** successive readings for a resumed session move from a known baseline of 100 to 130 and then 150
- **THEN** the interval contributes 50 and a missing baseline or unexplained reset leaves that interval unknown

#### Scenario: Multiple PRs
- **WHEN** a cycle spends $1 on each of two PRs and $2 without a known PR association
- **THEN** each PR shows $1, the unattributed amount remains visible and the cycle shows $4

### Requirement: Reconcile release publication by tag
The store SHALL keep one outcome per repository and exact release tag. A published non-draft GitHub Release SHALL establish publication. A failed or timed-out publication attempt SHALL establish failure only when it is the latest relevant attempt, publication is confirmed absent and lookup coverage is sufficient. The store SHALL deduplicate Actions attempts by repository, run ID and attempt number and preserve earlier failures separately from task and step totals.

#### Scenario: Recover across triggers
- **WHEN** a milestone-triggered publication fails, a rerun fails and a tag-triggered run publishes the same version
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
