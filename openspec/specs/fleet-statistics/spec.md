# fleet-statistics Specification

## Purpose

Defines the figures, comparisons and signals that show where factories spend money, tokens, quota and time, and the hub page that presents them.

## Requirements

### Requirement: Statistics page
The hub SHALL serve a Statistics page for all listed repositories or one of them, for the last 7 or 30 UTC days including today. The overview SHALL link to it. The address SHALL keep the period and the repository. The page SHALL be read-only, refresh like the overview and stay readable on a screen 360 CSS pixels wide without sideways scrolling.

#### Scenario: One repository
- **WHEN** the operator selects one repository and 30 days and reloads the page
- **THEN** the page shows the same repository and period

#### Scenario: Factory of an older version
- **WHEN** a repository has no daily or task records
- **THEN** its row says `no data yet`, and the figures cover the other repositories

#### Scenario: Stopped factory
- **WHEN** a factory that delivered tasks in the period is stopped
- **THEN** its tasks count as before

### Requirement: Hub quiet hours
Only the hub SHALL accept `--time-zone <IANA name>` and `--quiet-hours <HH:MM-HH:MM>` after the `hub` command. The defaults SHALL be the server's local time zone and no quiet hours. An empty `--time-zone` value and `Local` SHALL be invalid. A range SHALL use two distinct 24-hour clock times. The hub SHALL report the invalid flag and value, open no port and exit with code `2` for an invalid value.

#### Scenario: Server defaults
- **WHEN** the hub starts with only `--ui`
- **THEN** the page shows `server time` with the current UTC offset and says quiet hours are off
- **AND** figures and signals use elapsed times and slot shares over all hours

#### Scenario: Invalid settings
- **WHEN** the hub receives `--time-zone ""`, `--time-zone Local`, an unknown zone, a malformed range, a time outside the 24-hour clock or equal range endpoints
- **THEN** it names the invalid flag and value, opens no port and exits with code `2`

### Requirement: Apply the current schedule
Factories SHALL record times only in UTC. The hub SHALL apply its current schedule to recorded data in both UTC periods. The range SHALL repeat daily, include its start and exclude its end. An end earlier than the start SHALL wrap past local midnight. The hub SHALL use the local clock time at each UTC instant, including during clock changes. Periods and task membership SHALL stay in UTC.

#### Scenario: Warsaw clock changes
- **WHEN** the hub uses `Europe/Warsaw` and `00:00-10:00` and a human wait runs from local midnight to 10:00 on the spring or autumn clock-change day
- **THEN** the elapsed duration is 9 hours in spring and 11 hours in autumn, and the duration outside quiet hours is zero on both days

#### Scenario: Range across midnight
- **WHEN** quiet hours are `22:00-06:00` in UTC and a human wait lasts from 21:00 to 07:00
- **THEN** two of its ten hours are outside quiet hours

#### Scenario: Recalculate recorded history
- **WHEN** a wait from 02:00 to 08:00 UTC was recorded in each period and the hub is restarted in UTC with quiet hours changing from `00:00-06:00` to `00:00-04:00`
- **THEN** both periods show four hours of the wait outside quiet hours instead of two, using the same records and the same UTC periods

### Requirement: Separate reading
The hub SHALL read statistics data apart from the overview, with a size limit per file, and SHALL NOT delay the overview for it. After one failed read the last values SHALL stay.

#### Scenario: Oversized file
- **WHEN** the task records of one of three repositories exceed the limit
- **THEN** its row gives the reason, the figures cover the other two repositories and the overview keeps updating

### Requirement: Outdated or unusable data
The data of a repository SHALL be outdated if its daily records are more than 5 minutes older than the `heartbeat_at` in its `state.json`, or do not confirm that the last write of the task records succeeded. A repository with outdated, missing, damaged or too large data SHALL be left out of all figures, comparisons and signals of both periods. Its row SHALL say `recorded until <time>` or another reason. The page SHALL say how many of the selected repositories it counts.

#### Scenario: Rollback
- **WHEN** one of three repositories has worked for two days with an older factory that writes no statistics
- **THEN** its row says `recorded until <time>`, and the figures of both periods cover 2 of 3 repositories

#### Scenario: Failed last write
- **WHEN** a factory stopped after a failed write of its task records
- **THEN** its row gives the reason, and its tasks count in no figure

#### Scenario: Return after a rollback
- **WHEN** a version with statistics starts again in that repository
- **THEN** the repository counts again, and the coverage of slot use shows the incomplete days

### Requirement: Figures per delivered task
The page SHALL aggregate cost, tokens, delivery time and phases across all runs of a task and count it in the period of its merge. Cost and time per task SHALL show the median, 90th percentile and task count. The page SHALL show tasks that ended without a merge separately with cost and tokens in the period they ended. It SHALL NOT estimate missing costs.

#### Scenario: Only partial costs available
- **WHEN** no delivered task reports cost for every eligible step but some report cost for part of their steps
- **THEN** cost per task SHALL show the median reported cost of those partial tasks, their count and the lower-bound marks `≥` and `partial`
- **AND** it SHALL omit the 90th percentile, comparison and signal

#### Scenario: Total without complete cost coverage
- **WHEN** a sum of reported costs for finished tasks includes no task with cost for every eligible step
- **THEN** the page SHALL mark the sum as a lower bound with `≥` and `partial`

#### Scenario: Interrupted and resumed
- **WHEN** a run is interrupted and a later run of the same task delivers the merged pull request
- **THEN** the page shows one delivered task with the cost of both runs and no task without a merge

#### Scenario: Merged after the period
- **WHEN** a task starts in one period and is merged in the next
- **THEN** it counts only in the next period

#### Scenario: Reviewer without cost
- **WHEN** every delivered task has a coder that reports cost and a reviewer that reports none
- **THEN** cost per task reads `≥` the median reported cost and `partial`, with the number of those tasks and without a change

### Requirement: All agent work
Totals by provider, model and role SHALL cover all agent steps that finished in the period, including release archives and tasks that are unfinished or failed. The page SHALL label them differently from the figures of delivered tasks.

#### Scenario: Open pull request
- **WHEN** a task costs $4 today and its pull request stays open
- **THEN** today's totals include $4 and the figures of delivered tasks do not

### Requirement: Comparison with the previous period
Medians, shares and averages SHALL show their change against the period of equal length directly before. Sums SHALL NOT be compared. A figure SHALL be compared only if every counted repository that worked in the previous period recorded that figure from the start of that period or from its own first run. A figure that needs the new records SHALL NOT be compared if a period contains an incomplete day. If the previous value is zero, both values SHALL appear without a percentage.

#### Scenario: Upgraded factory
- **WHEN** a factory with 60 days of runs was upgraded five days ago
- **THEN** cost per task and delivery time have a 7-day comparison, and slot use has none

### Requirement: Coverage
Every figure SHALL state how many tasks, steps, days or hours it covers when some are unknown. An unknown value SHALL NOT read as zero or enter a comparison. The page SHALL say that cost is the amount reported by the provider and can differ from the bill of a subscription.

#### Scenario: Provider without cost
- **WHEN** 6 of 20 delivered tasks used a provider that reports no cost
- **THEN** the median cost covers 14 of 20 tasks and the provider's cost reads `unknown`

### Requirement: Time by phase
The page SHALL split delivery time into coding, review, fix, conflict repair, limit pause, after Ready and other. These phases SHALL NOT overlap and SHALL add up to the delivery time. The last wait after Ready SHALL split into CI and merge at the merged head's first pass during the wait. If the run's last result for that head was already `passed` at the start, CI time SHALL be zero. The split SHALL be unknown unless one run recorded the confirmed start and the pass.

#### Scenario: Merge the next morning
- **WHEN** a pull request becomes Ready, CI passes after 4 minutes and the merge follows 8 hours later
- **THEN** the task has 8 hours and 4 minutes after Ready, split into 4 minutes of CI and 8 hours of merge

#### Scenario: CI fails first
- **WHEN** CI fails 10 minutes after Ready, a fix takes 20 minutes, the pull request becomes Ready again, CI passes after 5 minutes and the merge follows 60 minutes later
- **THEN** the task has 75 minutes after Ready and 20 minutes of fix, and the last wait has 5 minutes of CI and 60 minutes of merge

### Requirement: Task time outside quiet hours
The hub SHALL subtract only human wait during quiet hours from delivery time. If an unknown wait's outer UTC bounds are missing or overlap quiet hours, the hub SHALL mark the affected adjusted times unknown. Otherwise it SHALL leave those times unchanged. The wait itself SHALL stay unknown.

#### Scenario: Delivery across quiet hours
- **WHEN** a task takes 12 hours to deliver, including 9 hours waiting for a human merge of which 5 hours are quiet
- **THEN** the page shows 12 hours elapsed and 7 hours adjusted delivery time, and a 9-hour merge wait with 4 hours outside quiet hours

#### Scenario: Unknown wait outside quiet hours
- **WHEN** quiet hours are `00:00-10:00` UTC and the only possible human wait in a four-hour delivery is an unsplit wait from 13:00 to 15:00 UTC
- **THEN** elapsed and adjusted delivery time are both four hours and human wait is unknown

#### Scenario: Escalation across quiet hours
- **WHEN** quiet hours are `00:00-10:00` UTC and an escalated run ends at 21:00 UTC with no further run before the merge at 08:00 UTC the next day
- **THEN** elapsed delivery time stays known and adjusted delivery time is unknown

#### Scenario: Missing bounds
- **WHEN** quiet hours are set and an unknown human wait has no recorded bounds
- **THEN** adjusted delivery time is unknown

### Requirement: Quiet hours on the page
The page SHALL show quiet hours as off or give their range, configured zone name (`server time` by default) and current UTC offset. With a range set, it SHALL show elapsed and adjusted human wait and delivery time, including measured zeros. Phase times SHALL offer a fixed list of possible reasons including `no CI result recorded`, merge without a recorded pass, restart before the first pass, Draft outside repair and escalation without a later run.

#### Scenario: Missing CI coverage
- **WHEN** all ten tasks have unsplit waits across quiet hours because no `pull_request` workflow ran
- **THEN** adjusted delivery time covers 0 of 10 tasks and the fixed list next to the count includes `no CI result recorded`

### Requirement: Wait after Ready
A wait after Ready SHALL start when a run records that the factory made the pull request Ready, or when the run waits again after a repair that left it Ready. It SHALL end with a repair, closure or merge, or when the watcher sees the pull request in Draft, and SHALL continue through a restart. A pull request that is found Ready after a restart SHALL NOT confirm a start. Without a confirmed start the time SHALL stay in other, and the time after Ready SHALL be unknown and marked.

#### Scenario: Repair without a second Ready
- **WHEN** a pull request waits 10 minutes, a fix of 20 minutes leaves it Ready, and the merge follows 60 minutes later
- **THEN** the task has 70 minutes after Ready and 20 minutes of fix

#### Scenario: Crash right after Ready
- **WHEN** the factory dies after GitHub made the pull request Ready but before the run records it, CI passes during the downtime, and the next run finds the pull request Ready with a passed CI and later sees the merge
- **THEN** the time after Ready and its split are unknown, and the time since the last recorded phase is in other

#### Scenario: Restart during the wait
- **WHEN** a run records Ready, the factory restarts, and the next run sees the passed CI and the merge
- **THEN** the whole wait after Ready is known and its split is unknown

#### Scenario: Another head merged
- **WHEN** CI passed on one head and a later head is merged without an observed CI result
- **THEN** the wait after Ready is known and its split is unknown

### Requirement: Ready again after a return to Draft
After a return to Draft, the time until a new confirmed start SHALL be in other, except agent work and limit pauses. If a person makes the pull request Ready after a return to Draft, this SHALL NOT confirm a start, and an earlier passed CI SHALL NOT be used for the split. If the factory makes it Ready again, this SHALL be a confirmed start.

#### Scenario: Returned to Draft overnight
- **WHEN** a run records Ready, CI passes, a person returns the pull request to Draft, the watcher sees it, and the next morning a person makes the same head Ready and it is merged
- **THEN** the time after Ready and its split are unknown, and the time from the observed Draft to the merge is in other

### Requirement: Review rounds
The page SHALL show the average number of logical review rounds per delivered task with a review, and the share of these tasks approved in the first round. A retry or resume of the same round SHALL NOT add a round. A recorded round SHALL count even if its reviewer never started. A task whose first round has no recorded verdict SHALL be left out of the share.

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
The page SHALL show the shares of code, tests, test data, documentation and other files in all added and deleted lines of the delivered tasks with a known size. A size without `test_data` SHALL be unknown. It SHALL say that lines measure neither effort nor time.

#### Scenario: More documentation than code
- **WHEN** the tasks of a period changed 300 lines of code, 100 of tests, 100 of test data, 400 of documentation and 100 of other files
- **THEN** the page shows 30% code, 10% tests, 10% test data, 40% documentation and 10% other

#### Scenario: Mixed recording formats
- **WHEN** one delivery has a measured zero for test data and another has a size without `test_data`
- **THEN** only the first contributes lines and the page shows `known for 1 of 2 tasks`

#### Scenario: Upgrade during the previous period
- **WHEN** a counted repository worked before it started recording test data in the previous period
- **THEN** the page omits all five comparisons even if earlier sizes exist

#### Scenario: Return after a downgrade
- **WHEN** an older factory rewrites `tasks.json` without `test_data_started_at` and the factory upgrades again
- **THEN** comparisons use the new start even if runs from before the downgrade include test data

### Requirement: Share of test time
The page SHALL show the summed test time divided by the summed duration of the coding and fix steps with complete command time of the delivered tasks. Steps with partial or unknown command time SHALL enter neither sum. The page SHALL show how many of the coding and fix steps and of the delivered tasks the share covers.

#### Scenario: Partial step
- **WHEN** one task has a complete step of 60 minutes with 30 minutes of tests and a partial step of 100 minutes, and another task has a complete step of 40 minutes without commands
- **THEN** the page shows 30% test time for 2 of 3 steps and 2 of 2 tasks

### Requirement: Slot use
The page SHALL show the share of slot time spent working, waiting for a merge, paused and free, and split free time by its reason. Time without a running factory SHALL NOT count.

#### Scenario: Empty queue
- **WHEN** a factory with two slots runs for 10 hours, works in one slot for 5 hours and has no other eligible task
- **THEN** the page shows 25% working and 75% free with the reason `no_tasks`

### Requirement: Merge-related slot time outside quiet hours
With quiet hours set, the page SHALL show both elapsed and outside-hours slot time for merge waits and `blocked_by_merge`. For a UTC hour partly in quiet hours it SHALL use the fraction outside quiet hours to estimate the outside-hours total and label it as estimated.

#### Scenario: Partial UTC hour
- **WHEN** one UTC hour holds 20 slot minutes waiting for merge and 10 slot minutes with `blocked_by_merge`, and half of that hour is in quiet hours
- **THEN** the page shows both elapsed values and estimates 10 and 5 slot minutes outside quiet hours, respectively

### Requirement: Limit use
The page SHALL show the observed use of each weekly limit in points as a lower bound, with the number of days it covers. For several repositories it SHALL take the largest value of each day and add up the days. It SHALL say that this assumes one account per provider and includes use outside the factories. It SHALL NOT divide the use among tasks.

#### Scenario: Two factories on one account
- **WHEN** one factory records 20 points on a day and another 15 points of the same limit
- **THEN** the page shows at least 20 used points for that day

### Requirement: Signals
The page SHALL show a signal when a figure meets its documented threshold and minimum sample, with the current value, the previous value or threshold and the number of tasks or hours. It SHALL count all checks as fired, within their threshold or without enough data, and SHALL list each check with its value, threshold and sample. Signals SHALL NOT name a cause and SHALL NOT change the overview's list of repositories that need attention.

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
A comparison of tasks SHALL need at least 10 tasks with a known value in both periods, and other task signals at least 10 tasks. Slot signals SHALL be computed per repository. The test time signal SHALL need steps with complete command time in at least 10 different tasks, and these SHALL be at least half of all coding and fix steps of the delivered tasks. A limit reading older than 30 minutes SHALL NOT cause a signal. A weekly limit that is used up SHALL cause a signal until its reset.

#### Scenario: Too few tasks
- **WHEN** the median cost of 6 tasks is $8 after $5 for 15 tasks in the period before
- **THEN** no signal appears and the figure still shows its change

#### Scenario: Two short runs
- **WHEN** two factories each ran for 12 hours without an eligible task
- **THEN** no slot signal appears

#### Scenario: Used up weekly limit
- **WHEN** the latest reading of a weekly limit is 10 minutes old and shows 100% before the reset
- **THEN** a signal says that the limit is already reached and shows the reset time

#### Scenario: Few measured steps
- **WHEN** one task has nine steps with complete command time and nine other tasks have one partial step each
- **THEN** no signal for test time appears

### Requirement: Quiet hours in merge and After Ready signals
With a range set, the merge and After Ready signals SHALL compare adjusted times under the current schedule. Each sample SHALL use delivered tasks with positive known elapsed time and known adjusted time, including adjusted zero. Merge SHALL count only the part of the final merge wait outside quiet hours. After Ready SHALL subtract human wait during quiet hours across all confirmed waits.

#### Scenario: Merge signal with a measured zero
- **WHEN** ten human merge waits in each period have positive elapsed times, the earlier waits all fall within quiet hours, and the current waits each have ten minutes outside quiet hours
- **THEN** the merge signal compares a known median of zero with ten minutes and counts ten tasks in each sample

#### Scenario: CI stays in After Ready
- **WHEN** a known After Ready wait has 20 minutes of CI and 60 minutes of human merge wait, all in quiet hours
- **THEN** the After Ready signal sample uses 20 minutes, and the merge signal sample uses zero

#### Scenario: Two waits across a repair
- **WHEN** quiet hours are `00:00-10:00` UTC, waits run from 20:00 to 08:00 and 08:40 to 09:00 UTC, and each head passes CI five minutes into its wait
- **THEN** After Ready falls from 12 hours 20 minutes to 4 hours 5 minutes and the final merge wait falls from 15 minutes to zero

### Requirement: Quiet hours in slot signals
For `Blocked by merges`, the hub SHALL require at least 24 hours of factory running time outside quiet hours. It SHALL divide `blocked_by_merge` slot time by all recorded slot time over those same hours. A zero denominator SHALL yield no share or signal. For `No eligible tasks`, both the 24-hour minimum and the share of `no_tasks` slot time SHALL use all hours.

#### Scenario: Slot denominators
- **WHEN** a one-slot factory runs for 40 hours and records `no_tasks` for all 16 quiet hours
- **AND** outside quiet hours it records 6 hours of `blocked_by_merge` and 18 hours of work
- **THEN** both signals appear with 25% (6 of 24) for `Blocked by merges` and 40% (16 of 40) for `No eligible tasks`

#### Scenario: Too little running time outside quiet hours
- **WHEN** a one-slot factory runs for 24 hours, spends all 10 quiet hours in `no_tasks` and 3 of the 14 other hours in `blocked_by_merge`
- **THEN** only `No eligible tasks` appears even though 3 of 14 exceeds 20%

#### Scenario: No recorded slot time outside quiet hours
- **WHEN** a factory runs only in quiet hours and reaches 24 recorded running hours across several days
- **THEN** it has no `Blocked by merges` signal

### Requirement: Tasks behind the figures
The page SHALL list the five most expensive and the five slowest delivered tasks of the period. Each SHALL link to its pull request. If its record says that the dashboard lists the task, a second link SHALL point to its task page in the repository dashboard that the hub serves. The second link is best effort: it may not open if the saved dashboard is missing or older than the task records. Only the link to the pull request is guaranteed.

#### Scenario: Expensive task
- **WHEN** the operator opens a task that the dashboard lists
- **THEN** one link points to the task page through the hub and another opens the pull request

#### Scenario: Older task
- **WHEN** a listed task is no longer in the dashboard's history
- **THEN** it has only the link to the pull request

#### Scenario: Saved dashboard is missing or older
- **WHEN** the factory is stopped and its saved dashboard is missing or older than the task records
- **THEN** the link to the pull request still works, and the second link may not open

### Requirement: Local statistics only
Statistics data and the link to the page SHALL appear only in the local output of the hub. Published data SHALL NOT contain them.

#### Scenario: Hub with publishing
- **WHEN** a hub serves the local page and also publishes to a site
- **THEN** the published overview has no Statistics link
