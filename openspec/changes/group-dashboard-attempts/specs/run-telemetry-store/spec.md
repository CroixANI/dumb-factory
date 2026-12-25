## ADDED Requirements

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
