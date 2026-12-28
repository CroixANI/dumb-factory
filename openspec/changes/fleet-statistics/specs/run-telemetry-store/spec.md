# Spec Delta

## ADDED Requirements

### Requirement: Provider limit history
The writer SHALL append a limit reading to a history when a used share changes by at least one point, a reset time changes or the last entry of that provider group is one hour old. It SHALL NOT start an additional read for the history.

#### Scenario: Unchanged limit
- **WHEN** ten readings within one hour report the same share and reset
- **THEN** the history contains one of them

#### Scenario: Older reading
- **WHEN** a reading is older than the last entry of its provider
- **THEN** the history does not change

### Requirement: Slot history
In continuous mode the writer SHALL record how many slots are working, waiting for a merge, paused and free whenever this changes, and one reason for free slots: provider pause, pull request limit, unknown, blocked by a pull request that waits for a merge, blocked by other issues or no ready task. Recording SHALL NOT cause a GitHub request or delay dispatch.

#### Scenario: Blocked by an open pull request
- **WHEN** the only ready task is blocked by an issue whose pull request waits for a merge
- **THEN** the free slot has the reason `blocked_by_merge`

#### Scenario: Failed discovery
- **WHEN** GitHub cannot be read
- **THEN** the free slots have the reason `unknown`

#### Scenario: Crash
- **WHEN** a factory is killed and starts again three hours later
- **THEN** the history ends at the last heartbeat before the crash and continues at the new start

### Requirement: Command time of agents
For providers that report the start and end of a command, a step SHALL store the time spent in test commands, check commands and other commands and the number of test commands. Overlapping commands SHALL count once. The command text SHALL NOT be stored. For other providers the values SHALL be unknown.

#### Scenario: Parallel commands
- **WHEN** two test commands run at the same time for 60 seconds
- **THEN** the step has 60 seconds of test time and two test commands

#### Scenario: Agent stopped during a test
- **WHEN** a step ends while a test command runs
- **THEN** the time until the end of the step counts as test time

#### Scenario: No commands reported
- **WHEN** a provider reports no command events
- **THEN** the command time is unknown and not zero

### Requirement: Change size
After publication and after each push the factory SHALL record the added and deleted lines between the merge base and the published head, grouped into code, tests, documentation and other files. A failed count SHALL leave the size unknown and SHALL NOT affect delivery.

#### Scenario: Fix after review
- **WHEN** a fix is pushed after the first review
- **THEN** the recorded size describes the new head

#### Scenario: Binary file
- **WHEN** a change contains a binary file
- **THEN** the file counts as another file without lines

### Requirement: Task records
The writer SHALL store one versioned record per finished task with its identity, outcome, times, phases, usage, review rounds, conflicts, CI results after approval, escalations, command time and change size. A record SHALL follow the same grouping as the dashboard. It SHALL contain no log path, agent text or comment body.

#### Scenario: First start of a new version
- **WHEN** a factory with existing runs starts for the first time with task records
- **THEN** the finished tasks of the last 90 days have records, and values that were not measured are unknown

#### Scenario: Merge found later
- **WHEN** a pull request of a task that ended without a merge is merged later
- **THEN** the task's record shows the merge and no second record exists

### Requirement: Retention of statistics data
At start the writer SHALL remove limit entries, slot entries and task records older than 90 days. Run records SHALL stay. A damaged line in a history SHALL NOT hide the other entries.

#### Scenario: Long-running repository
- **WHEN** a factory starts after 200 days of use
- **THEN** the histories cover at most the last 90 days and every run record is still present
