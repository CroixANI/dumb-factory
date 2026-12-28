# Spec Delta

## Purpose

Defines the figures, comparisons and signals that show where factories spend money, tokens, quota and time, and the hub page that presents them.

## ADDED Requirements

### Requirement: Statistics page
The hub SHALL serve a Statistics page for all listed repositories or one of them, for the last 7 or 30 UTC days including today. The overview SHALL link to it and SHALL show in that link the number of signals for 7 days and all repositories. The address SHALL keep the period and the repository. The page SHALL be read-only, refresh like the overview and stay readable on a screen 360 CSS pixels wide without sideways scrolling.

#### Scenario: One repository
- **WHEN** the operator selects one repository and 30 days and reloads the page
- **THEN** the page shows the same repository and period

#### Scenario: Factory of an older version
- **WHEN** a repository has no daily or task records
- **THEN** its row says `no data yet` and the other repositories are unaffected

#### Scenario: Stopped factory
- **WHEN** a factory that delivered tasks in the period is stopped
- **THEN** its tasks count as before

### Requirement: Separate reading
The hub SHALL read statistics data apart from the overview, with a size limit per file, and SHALL NOT delay the overview for it. A file that is too large or damaged SHALL make only the figures of its repository unknown. After one failed read the last values SHALL stay.

#### Scenario: Oversized file
- **WHEN** the task records of one of three repositories exceed the limit
- **THEN** its figures are unknown, the other two repositories keep theirs and the overview keeps updating

### Requirement: Figures per delivered task
Cost, tokens, delivery time and phases SHALL be computed per task over all its runs. A task SHALL count in the period of its merge. Cost and time per task SHALL show the median, the 90th percentile and the number of tasks. Tasks that ended without a merge SHALL be shown separately with their cost and tokens, in the period in which they ended.

#### Scenario: Interrupted and resumed
- **WHEN** a run is interrupted and a later run of the same task delivers the merged pull request
- **THEN** the page shows one delivered task with the cost of both runs and no task without a merge

#### Scenario: Merged after the period
- **WHEN** a task starts in one period and is merged in the next
- **THEN** it counts only in the next period

### Requirement: All agent work
Totals by provider, model and role SHALL cover all agent steps that finished in the period, including release archives and tasks that are unfinished or failed. The page SHALL label them differently from the figures of delivered tasks.

#### Scenario: Open pull request
- **WHEN** a task costs $4 today and its pull request stays open
- **THEN** today's totals include $4 and the figures of delivered tasks do not

### Requirement: Comparison with the previous period
Medians, shares and averages SHALL show their change against the period of equal length directly before. Sums SHALL NOT be compared. A figure SHALL be compared only if every repository that worked in the previous period recorded that figure from the start of that period or from its own first run. If the previous value is zero, the page SHALL show both values without a percentage.

#### Scenario: Upgraded factory
- **WHEN** a factory with 60 days of runs was upgraded five days ago
- **THEN** cost per task and delivery time have a 7-day comparison, and slot use has none

### Requirement: Coverage
Every figure SHALL state how many tasks, steps, days or hours it covers when some are unknown. An unknown value SHALL NOT read as zero or enter a comparison. The page SHALL say that cost is the amount reported by the provider and can differ from the bill of a subscription.

#### Scenario: Provider without cost
- **WHEN** 6 of 20 delivered tasks used a provider that reports no cost
- **THEN** the median cost covers 14 of 20 tasks and the provider's cost reads `unknown`

### Requirement: Time by phase
The page SHALL split delivery time into coding, review, fix, conflict repair, limit pause, after Ready and other. These phases SHALL NOT overlap and SHALL add up to the delivery time. The wait after Ready SHALL end with a repair, closure or merge. The last wait SHALL be split into CI and merge at the first passed CI of the merged head, but only if one run observed the start of this wait and that result. Otherwise the split SHALL be unknown and the whole wait SHALL stay known.

#### Scenario: Merge the next morning
- **WHEN** a pull request becomes Ready, CI passes after 4 minutes and the merge follows 8 hours later
- **THEN** the task has 8 hours and 4 minutes after Ready, split into 4 minutes of CI and 8 hours of merge

#### Scenario: CI fails first
- **WHEN** CI fails 10 minutes after Ready, a fix takes 20 minutes, the pull request becomes Ready again, CI passes after 5 minutes and the merge follows 60 minutes later
- **THEN** the task has 75 minutes after Ready and 20 minutes of fix, and the last wait has 5 minutes of CI and 60 minutes of merge

#### Scenario: Another head merged
- **WHEN** CI passed on one head and a later head is merged without an observed CI result
- **THEN** the wait after Ready is known and its split is unknown

### Requirement: Review rounds
The page SHALL show the average number of logical review rounds per delivered task with a review, and the share of these tasks approved in the first round. A retry or resume of the same round SHALL NOT add a round. A task whose first round has no recorded verdict SHALL be left out of the share.

#### Scenario: More rounds
- **WHEN** 8 of 10 tasks need one round, and the other 2 need two rounds in one period and five in the next
- **THEN** the share stays at 80% and the average rises from 1.2 to 1.8

#### Scenario: No review
- **WHEN** a task was delivered without a review
- **THEN** it counts in neither figure

#### Scenario: First round in a resume
- **WHEN** the only round was reviewed during a `resume` that recorded no verdict
- **THEN** the task counts with one round and is left out of the share

### Requirement: Change mix
The page SHALL show the shares of code, tests, documentation and other files in all added and deleted lines of the delivered tasks with a known size. It SHALL say that lines measure neither effort nor time.

#### Scenario: More documentation than code
- **WHEN** the tasks of a period changed 300 lines of code, 100 of tests, 500 of documentation and 100 of other files
- **THEN** the page shows 30% code, 10% tests, 50% documentation and 10% other

### Requirement: Slot use
The page SHALL show the share of slot time spent working, waiting for a merge, paused and free, and split free time by its reason. Time without a running factory SHALL NOT count.

#### Scenario: Empty queue
- **WHEN** a factory with two slots runs for 10 hours, works in one slot for 5 hours and has no other eligible task
- **THEN** the page shows 25% working and 75% free with the reason `no_tasks`

### Requirement: Limit use
The page SHALL show the observed use of each weekly limit in points as a lower bound, with the number of days it covers. For several repositories it SHALL take the largest value of each day and add up the days. It SHALL say that this assumes one account per provider and includes use outside the factories. It SHALL NOT divide the use among tasks.

#### Scenario: Two factories on one account
- **WHEN** one factory records 20 points on a day and another 15 points of the same limit
- **THEN** the page shows at least 20 used points for that day

### Requirement: Signals
The page SHALL show a signal when a figure meets its documented threshold and minimum sample, with the current value, the previous value or threshold and the number of tasks or hours. Signals SHALL NOT name a cause and SHALL NOT change the overview's list of repositories that need attention.

#### Scenario: Rising cost
- **WHEN** the median cost of 12 tasks is $8 after $5 for 15 tasks in the period before
- **THEN** a signal shows both values, `+60%` and both counts

#### Scenario: More review rounds
- **WHEN** the average of 10 tasks rises from 1.2 to 1.8 rounds with 10 tasks in the period before
- **THEN** a signal shows both averages and both counts

#### Scenario: Nothing to report
- **WHEN** no figure meets its threshold
- **THEN** the page says that there are no signals

### Requirement: Minimum samples of signals
A comparison of tasks SHALL need at least 10 tasks with a known value in both periods, and other task signals at least 10 tasks. Slot signals SHALL be computed for each repository and SHALL need 24 hours of its own running time. The test time signal SHALL also need complete command time in at least half of the coding and fix steps. A limit reading older than 30 minutes SHALL NOT cause a signal.

#### Scenario: Too few tasks
- **WHEN** the median cost of 6 tasks is $8 after $5 for 15 tasks in the period before
- **THEN** no signal appears and the figure still shows its change

#### Scenario: Two short runs
- **WHEN** two factories each ran for 12 hours without an eligible task
- **THEN** no slot signal appears

#### Scenario: Few measured steps
- **WHEN** tests took 80% of the only coding step with complete command time
- **THEN** no signal for test time appears

### Requirement: Tasks behind the figures
The page SHALL list the five most expensive and the five slowest delivered tasks of the period. Each SHALL link to its task page in the repository dashboard while the dashboard lists the task, and otherwise to its pull request.

#### Scenario: Expensive task
- **WHEN** the operator opens a task that the dashboard lists
- **THEN** the task page of that repository opens through the hub

#### Scenario: Older task
- **WHEN** a listed task is no longer in the dashboard's history
- **THEN** its link opens the pull request

### Requirement: Local statistics only
Statistics data, the link to the page and the number of signals SHALL appear only in the local output of the hub. Published data SHALL NOT contain them.

#### Scenario: Hub with publishing
- **WHEN** a hub serves the local page and also publishes to a site
- **THEN** the published overview has no Statistics link and no number of signals
