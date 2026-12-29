# Spec Delta

## ADDED Requirements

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
After publication and after each push the factory SHALL record the added and deleted lines between the merge base and the published head, grouped into code, tests, documentation and other files, together with both commits. A renamed file SHALL count only its changed lines, under its new path. The size of a task SHALL be the record of the merged head and otherwise unknown. A failed count SHALL NOT affect delivery.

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
