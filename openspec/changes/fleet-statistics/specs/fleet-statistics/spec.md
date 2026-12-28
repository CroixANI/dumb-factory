# Spec Delta

## Purpose

Defines the indicators, comparisons and signals that show where factories spend money, tokens, quota and time, and the hub page that presents them.

## ADDED Requirements

### Requirement: Statistics page
The hub SHALL serve a Statistics page for all listed repositories or one of them, for the last 7 or 30 UTC days including today. The overview SHALL link to it and SHALL show the number of current signals in that link. The address SHALL keep the period and the repository. The page SHALL be read-only, refresh like the overview and stay readable on a screen 360 CSS pixels wide without sideways scrolling.

#### Scenario: One repository
- **WHEN** the operator selects one repository and 30 days and reloads the page
- **THEN** the page shows the same repository and period

#### Scenario: Factory of an older version
- **WHEN** a repository has no task records or histories
- **THEN** its row says `no data yet` and the other repositories are unaffected

#### Scenario: Stopped factory
- **WHEN** a factory that delivered tasks in the period is stopped
- **THEN** its tasks count as before

### Requirement: Indicators per delivered task
Cost, tokens, delivery time and phases SHALL be computed per task over all its runs. A task SHALL count in the period of its merge. Cost and time per task SHALL show the median, the 90th percentile and the number of tasks. Tasks that ended without a merge SHALL be shown separately with their cost and tokens.

#### Scenario: Interrupted and resumed
- **WHEN** a run is interrupted and a later run of the same task delivers the merged pull request
- **THEN** the page shows one delivered task with the cost of both runs and no task without a merge

#### Scenario: Merged after the period
- **WHEN** a task starts in one period and is merged in the next
- **THEN** it counts only in the next period

### Requirement: Comparison with the previous period
Each main figure SHALL show its change against the period of equal length directly before. Without a known value in the previous period the page SHALL show no change.

#### Scenario: First week
- **WHEN** the histories began five days ago
- **THEN** the page shows the current values and no comparison

### Requirement: Coverage
Every figure SHALL state how many tasks, steps or hours it covers when some are unknown. An unknown value SHALL NOT read as zero or enter a comparison. The page SHALL say that cost is the amount reported by the provider and can differ from the bill of a subscription.

#### Scenario: Provider without cost
- **WHEN** 6 of 20 delivered tasks used a provider that reports no cost
- **THEN** the median cost covers 14 of 20 tasks and the provider's cost reads `unknown`

### Requirement: Time by phase
The page SHALL split delivery time into coding, review, fix, conflict repair, limit pause, CI, merge and other. The phases of a task SHALL NOT overlap and SHALL add up to its delivery time.

#### Scenario: Merge the next morning
- **WHEN** a pull request becomes Ready, CI passes after 4 minutes and the merge follows 8 hours later
- **THEN** the task has 4 minutes of CI and 8 hours of merge time

#### Scenario: CI not observed
- **WHEN** no CI result was recorded for the merged head
- **THEN** the CI phase of the task is unknown and the wait counts as merge time

### Requirement: Slot use
The page SHALL show the share of slot time spent working, waiting for a merge, paused and free, and split free time by its reason. Time without a running factory SHALL NOT count.

#### Scenario: Empty queue
- **WHEN** a factory with two slots runs for 10 hours, works in one slot for 5 hours and has no other ready task
- **THEN** the page shows 25% working and 75% free without ready tasks

### Requirement: Quota use
The page SHALL show how many points of each weekly limit were used in the period, merged from the readings of all repositories. The value per delivered task SHALL be marked as an upper bound that includes use outside the factories.

#### Scenario: Reset in the period
- **WHEN** the used share rises from 10% to 60%, the limit resets and the share rises from 0% to 20%
- **THEN** the page shows 70 used points

#### Scenario: Two factories on one account
- **WHEN** two factories record the same rise from 10% to 30%
- **THEN** the page shows 20 used points

### Requirement: Signals
The page SHALL show a signal when an indicator meets its documented threshold, with the current value, the previous value or threshold and the number of tasks or hours. A comparison SHALL need at least 10 tasks with a known value in both periods. Signals SHALL NOT name a cause and SHALL NOT change the overview's list of repositories that need attention.

#### Scenario: Rising cost
- **WHEN** the median cost of 12 tasks is $8 after $5 for 15 tasks in the period before
- **THEN** a signal shows both values, `+60%` and both counts

#### Scenario: Too few tasks
- **WHEN** the same change is based on 6 tasks
- **THEN** no signal appears and the figure still shows its change

#### Scenario: Nothing to report
- **WHEN** no indicator meets its threshold
- **THEN** the page says that there are no signals

### Requirement: Tasks behind the figures
The page SHALL list the five most expensive and the five slowest delivered tasks of the period and link each to its task page in the repository dashboard.

#### Scenario: Expensive task
- **WHEN** the operator opens the first entry of the most expensive tasks
- **THEN** the task page of that repository opens through the hub
