# Spec Delta

## ADDED Requirements

### Requirement: Daily records
The writer SHALL keep one versioned file with a record per UTC day for at most the newest 90 days that have data. It SHALL replace the file atomically at most once a minute and at stop, and SHALL repeat a failed write. The file SHALL hold agent usage by provider, model and role on the day each step finished, including release archives and unfinished or failed tasks. A write failure SHALL NOT affect delivery. Run records SHALL stay unchanged.

#### Scenario: Long-running repository
- **WHEN** a factory has worked every day for 200 days
- **THEN** the file holds the last 90 days and every run record is still present

#### Scenario: Release archive
- **WHEN** a release archive costs $2 and finishes today
- **THEN** today's agent usage includes the $2

#### Scenario: Damaged file
- **WHEN** the file cannot be decoded at start
- **THEN** the factory logs a warning, rebuilds agent usage from the run records and starts slot time and limit use again

### Requirement: Slot time
In continuous mode the writer SHALL add elapsed time per day to slots that are working, waiting for a merge, paused or free. Time without a running factory and gaps of more than one minute SHALL NOT count. Free slots SHALL NOT count after a stop signal or a quarantined slot. `--once` and a separate `resume` SHALL add no slot time.

#### Scenario: Crash
- **WHEN** a factory is killed, a separate `resume` runs, and the factory starts again three hours later
- **THEN** the three hours add no slot time and about one minute before the crash can be missing

#### Scenario: Midnight
- **WHEN** a slot works from 23:50 to 00:20 UTC
- **THEN** the first day has 10 minutes of working time and the second has 20 minutes

#### Scenario: Stop signal
- **WHEN** a factory with two slots receives a stop signal and one agent works for 5 more minutes
- **THEN** these minutes add 5 minutes of working time and no free time

### Requirement: Reasons for free slots
The writer SHALL add free slot time to the first reason that applies: provider pause, pull request limit, blocked by a Ready pull request that this factory watches until its merge, unknown, blocked by other issues or no eligible task. Recording the reason SHALL NOT cause a GitHub request or delay dispatch.

#### Scenario: Blocked by an open pull request
- **WHEN** the only waiting task is blocked by an issue whose Ready pull request this factory watches
- **THEN** the free slots have the reason `blocked_by_merge`

#### Scenario: Blocked by a Draft
- **WHEN** the only waiting task is blocked by an issue whose pull request is a Draft
- **THEN** the free slots have the reason `blocked`

#### Scenario: Incomplete data
- **WHEN** discovery fails, or the blockers of the only waiting task cannot be read
- **THEN** the free slots have the reason `unknown`

### Requirement: Observed limit use
For each provider, model group and window the writer SHALL add to the day of a reading the points by which the reading exceeds the highest share already seen in that window. The first reading of a day SHALL add nothing. A window SHALL be new, and count from zero, only when its reset time is more than one hour later than before. A day with fewer than two readings SHALL be unknown. The writer SHALL NOT start an additional read.

#### Scenario: Reading falls and rises
- **WHEN** the readings of one window on one day are 10%, 30%, 29% and 30%
- **THEN** the day has 20 points

#### Scenario: Reset during the day
- **WHEN** the readings of one day are 10% and 60%, and after a reset 20%
- **THEN** the day has 70 points

#### Scenario: Shifted reset time
- **WHEN** the reset time moves by two minutes and the share stays at 30%
- **THEN** no points are added

#### Scenario: Factory was stopped
- **WHEN** the last reading was 10% on Monday and the next readings are 40% and 45% on Thursday
- **THEN** Thursday has 5 points

### Requirement: Command time of agents
For providers that report the start and end of a command, a step SHALL store the observed time in test commands, check commands and other commands and the number of test commands. Start and end SHALL be paired by call ID. Each moment SHALL count once, in the first of these categories that applies. An unpaired or unreadable event SHALL add no time and SHALL mark the step as partial. The command text SHALL NOT be stored. For other providers the values SHALL be unknown.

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

#### Scenario: No commands reported
- **WHEN** a provider reports no command events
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
A record SHALL hold identity, outcome, times, phases, usage, review rounds, conflicts, CI results after Ready, escalations, command time, change size and whether the dashboard still lists the task. It SHALL contain no log path, agent text or comment body.

#### Scenario: Task beyond the dashboard's history
- **WHEN** newer tasks have pushed a task out of the dashboard's history
- **THEN** its record stays and says that the dashboard no longer lists it
