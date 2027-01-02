# Factory statistics

Open `/statistics` from the [hub overview](hub.md#statistics). Select all repositories or one repository and the last 7 or 30 UTC days, including today. The address keeps the selection, for example `/statistics?days=30&repository=owner/repo`. An unknown period selects 7 days. An unknown repository or a malformed address leaves the figures blank. The page explains each case.

The page refreshes like the overview. The hub reads statistics separately so the overview can update independently. The sections under Details start collapsed. Each shows a one-line summary.

## Schedule

Set these flags after `hub`. Restarting the hub applies the new schedule to both periods without changing the factory files or the UTC dates of the periods.

```sh
dumb-factory hub --ui 127.0.0.1:8090 --time-zone Europe/Warsaw --quiet-hours 22:00-08:00
```

| Flag | Default | Accepted values |
| --- | --- | --- |
| `--time-zone <IANA name>` | Server's local time zone | A name from the time zone database included in the binary. An empty value and `Local` are invalid. |
| `--quiet-hours <HH:MM-HH:MM>` | Off | Two different 24-hour clock times. The daily range includes the start and excludes the end. An earlier end falls on the next day. |

The page shows `quiet hours off`, or the range with the zone name or `server time` and the current UTC offset. Quiet hours follow the local clock through daylight saving changes. An invalid value makes the hub print the flag and value and exit with code `2` before listening.

## Reading the figures

The page shows how many selected repositories contribute. The repository row gives the reason when the hub excludes a repository from both periods and all signals. Missing, unreadable, damaged, oversized or newer files can cause this. The hub can keep the last values for one failed read. It also excludes a repository if [daily records](operations.md#daily-records) do not confirm the last task write or trail the factory heartbeat by more than five minutes. A stopped factory can still contribute.

| Label | Meaning |
| --- | --- |
| Coverage | The number of tasks, steps, days or repository hours with a measurement. Partial totals include only known values. |
| Zero | A measured zero counts in the sample. |
| Unknown | Some expected measurements are missing and the hub cannot calculate a value. The hub never substitutes zero. |
| No data | The period has nothing to measure for this figure, or coverage is complete and the denominator is zero. |
| Median | The middle known value, or the mean of the two middle values. |
| p90 | Sort the known values from smallest to largest. Take the value at position 90% of the sample size, rounded up, counting from one. |
| Change | Compare with the immediately preceding period of equal length. Shares change in percentage points. Medians and averages change in percent. A previous zero appears without a percentage. Totals have no comparison. |

A comparison needs both values. Some comparisons require a full recording history. These cover slot time, command time, change size, adjusted delivery time and all phase rows except elapsed delivery, coding, review, fix and conflict repair. Each contributing repository that worked in the previous period must have recorded that metric since the later of its first run and the start of that period. For changed lines, recording starts at [`test_data_started_at`](operations.md#change-sizes). An incomplete day in either period also suppresses those comparisons.

## Delivered and finished tasks

A delivery is one merged issue task. The merge date determines the period. All runs of the task count, even earlier ones. [Task records](operations.md#task-records) explain how retries, open PRs and later merges affect the history.

| Figure | What it counts |
| --- | --- |
| Delivered | Number of merged tasks, their reported cost and tokens. |
| Ended without a merge | Separate count, cost and tokens for tasks that ended in the period without a merge. |
| Cost per task | Median reported USD per delivered task. Provider reports can differ from a subscription bill. See [partial cost](#partial-cost). |
| Tokens per task | Median sum of input and output tokens per delivered task. |
| Delivery time | Median time from the first run's start to merge, including gaps between runs. |
| First-round approvals | Share of delivered tasks with a known first verdict that received approval in that round. |
| Review rounds per reviewed task | Total logical rounds divided by delivered tasks with a review. A recorded round counts even if the reviewer never started. Retries and resumes of that round add nothing. |
| Working share of slot time | Working slot time divided by total slot time. |

A task has a complete cost when every eligible step reported a cost. The cost figures use complete costs, except for [partial cost](#partial-cost). Tokens require complete input and output counts for the same number of steps. The Repositories table shows the delivery count and the five headline figures for each repository. Select a row to see its details.

**Most expensive** ranks delivered tasks by reported cost. **Slowest** always ranks them by elapsed delivery time. Each list includes up to five tasks with a known value for its ranking. Each row shows cost and elapsed delivery time. With quiet hours on, it also shows [adjusted delivery time](#adjusted-time) or `unknown` if the hub cannot calculate it. The row links to the PR when available. The PR opens in a new browser tab. A task still in dashboard history also has a task link. A missing or older saved dashboard may fail to open that task.

### Partial cost

A task has a partial cost when only some of its eligible steps reported one, for example when its reviewer reports no cost. The page shows a partial figure only where no task has a complete cost:

| Place | Partial figure |
| --- | --- |
| Cost per task and the Cost / task column | Median reported cost of the delivered tasks with a partial cost. |
| Reported cost under Finished tasks, per row | Sum of the reported cost of that row's tasks with a partial cost. |

A partial figure reads as a lower bound, for example `≥ $2.29`, with the word `partial`. The amount is rounded down. Coverage states how many tasks have a partial cost, for example `partial cost for 12 of 12 tasks`. The tables shorten it to `partial 12/12`.

A measured zero counts. Tasks without any reported cost stay out of the figure. If no task has a reported cost, the figure reads `unknown`. The hub never estimates a missing cost from tokens or prices.

A partial figure has no p90 and no comparison with the previous period, and it does not enter the cost signal. A period with only partial costs also gives no comparison for the other period. **Most expensive** ranks only tasks with a complete cost.

## Time by phase

The table shows medians and p90 across delivered tasks. The seven phases divide each task's delivery time. Their medians need not add up. Agent work takes priority over provider pauses, which take priority over Ready waits.

| Phase | Time included |
| --- | --- |
| Coding | Implementation steps. |
| Review | Review steps. |
| Fix | Fix steps, including CI repairs. |
| Conflict repair | Steps that resolve merge conflicts. |
| Limit pause | Recorded waits for provider limits. |
| After Ready | All confirmed waits from Ready until repair, return to Draft, closure or merge. |
| Other | Remaining time, including gaps and waits without a confirmed start. |

A wait starts when the factory makes the PR Ready or resumes waiting after a repair that left it Ready. A confirmed wait continues through a restart. Finding a PR already Ready cannot establish the start.

**CI in the last wait** runs until the first recorded pass for the merged head. **Merge in the last wait** covers the rest. The split requires the same run to confirm the start and record the pass. CI takes zero time if the last result for that head in that run was already a pass at the start.

**Human wait** overlaps the phases. It includes the time after CI passes in each confirmed wait and gaps after escalation until a later run. After a pass, it includes time a conflicting PR spends waiting for a paused provider or a free slot before repair starts.

A cancelled workflow or `action_required` gives the factory neither a pass nor a failure to record. An earlier `pending` can remain the last result. If a conflict repair ends that wait in the same run without a pass, the factory then counts zero human wait even though the actual wait is unknown. A repair after a recorded failure in the same run also counts zero human wait.

### Adjusted time

With quiet hours on, the hub subtracts only human wait inside the range. CI and agent work still count. Delivery and human wait use all such intervals. After Ready uses merge waits across repairs. Merge uses only the last wait. The headline and each repository row show adjusted delivery time when at least half of their current deliveries have a known adjustment. This threshold does not apply to individual tasks in either ranked list. The phase table shows coverage even below that threshold.

An unknown wait stays unknown. If its outer bounds lie entirely outside quiet hours, it leaves the adjustment unchanged. Missing bounds or any overlap make the affected adjusted time unknown. The page has a fixed list of possible reasons below the phases. It cannot identify the cause for a particular task.

| Possible reason | What is missing |
| --- | --- |
| no CI result recorded | There is no observation to locate the end of CI. |
| merge without a recorded pass | The PR merged before the factory saw a pass for the merged head. |
| restart before the first pass | The run that confirmed Ready did not see the first pass. |
| Draft outside repair | The watcher saw Draft. A person making the PR Ready again cannot confirm a new start for the factory. |
| escalation without a later run | No later run marks the end of the gap after escalation. |
| run of an older version | The run can lack phase or wait records. |

## Slot use

Running time adds the time each factory ran. Slot time adds the time of each recorded slot. Two slots running for an hour contribute two slot hours. Coverage counts UTC hours with running time per repository against all hours through the current hour. The page lists incomplete dates. See [daily records](operations.md#daily-records) for gaps, shutdown, work outside slots and the priority of free-slot reasons.

| Share | Numerator |
| --- | --- |
| Working | Occupied time outside merge waits and provider pauses. |
| Waiting for merge | Time a PR holds a slot while waiting for merge. |
| Paused | Time a provider pause holds an occupied slot. |
| Free | Unoccupied time, split by coder pause, open PR limit, merge blockers, unknown reason, open issue blockers or no eligible tasks. |

Every row uses all recorded slot time as its denominator, including the free-time breakdown. Waiting for merge and Blocked by merges also show durations. With quiet hours on, they show the portion outside the range. For a partially covered UTC hour the hub multiplies the recorded time by the fraction of that hour outside the range. It labels the result as estimated.

## Work, limits and changes

| Figure | Calculation and limits |
| --- | --- |
| All agent work | Steps that finished in the period by provider, model and role. Each row totals reported input tokens, output tokens and cost separately. This includes release archives and unfinished or failed tasks. It can differ from the totals by merge date. |
| Use of weekly limits | For each provider and group, take the largest observed increase across repositories each UTC day. Add those daily values in percentage points. Coverage counts days with a known increase. |
| Test time | Sum of test command time divided by total step duration for coding and fix steps of delivered tasks with complete command timing. Partial and missing steps enter neither sum. Coverage shows steps and distinct tasks. |
| Changed lines | Share of all added and deleted lines in code, tests, test data, documentation and other files across deliveries with a [known size for the merged head](operations.md#change-sizes). A size without `test_data` is unknown. The task counts toward coverage only in the denominator. Lines measure neither effort nor time. |

Weekly use assumes **one account per provider**. Readings identify the provider and group but carry no account identity the hub can compare. Different accounts can hide usage. Select one repository to isolate its readings. The result is a lower bound because the factory can miss increases between readings. A day needs at least two readings with a used share. Usage outside the factories also counts, so the hub cannot allocate it to tasks.

## Sessions outside factories

This section shows recorded Claude Code and Codex sessions that ran outside the factories, such as a session that plans a release. The hub reads the records from `.sessions` in the state directory, next to the repository owners, and refreshes them like the factory statistics. It never writes them. [`dumb-factory session record`](operations.md#record-a-session-outside-factories) records a Claude Code or Codex session, or all sessions that started in one folder. The [`record-session` skill](tool-setup.md#session-skill) tells an agent how to run it.

The section appears even if no factory is listed or none has usable data. It adds no repository to the selection and does not change the repository count. Its numbers enter no other figure, comparison or signal. A selected repository shows only its sessions. Sessions without a repository count only when all repositories are selected.

Three tables give the sessions, input and output tokens and reported cost. The first is by category, with a row for all sessions. The second is by provider and model. The third is by [task label](operations.md#task-labels). A session counts once in each row where it has usage on a day of the period. Only the usage of these days counts.

The table by task puts each session in exactly one row, so its rows add up to the row for all sessions:

| Labels of the session | Row |
| --- | --- |
| One | The row of this label. It adds up all sessions with this label, such as the orchestrator, the author and the reviewers of one pull request. |
| Several | A `Shared by` row for this exact set of labels, which lists them all. The usage is not divided and is not part of the rows of single labels. |
| None | `No task`. |

Single labels come first, then shared rows, then `No task`. Labels are shown as plain text and never as links, because nobody checked them. Two spellings of one label give two rows.

| Text | Meaning |
| --- | --- |
| `known for 1 of 2 sessions` | Only 1 session of the row reported the value for all its usage. The sum still includes every amount that was reported, also from the other sessions, so it can be too low. A row can show a sum with `known for 0 of 1 session`. |
| `unknown` | No session of the row reported the value. The hub never shows zero for it. |
| `≥` with `lower bound` | A record of the row misses usage, so the sum can be higher. The hub rounds the shown amount down. |
| `about` with `approximate` | A record of the row can place usage on a later day than the one where it happened. The sum can include usage from before the period, so it can be too high or too low. The row adds `and can be missing` if a record also misses usage. |

Coverage has these limits:

- Only recorded sessions count. The turn that recorded a session can be missing.
- The section says when the hub has not read the records yet and when no session is recorded in the period. It then shows no cost.
- The hub leaves out a record that it cannot read, that is damaged or too large, or that comes from a newer version. The section counts such records in a note.
- [Use of weekly limits](#work-limits-and-changes) can include the same sessions, because it counts all use of the account.

## Signals

Signals describe the selection and leave **Needs attention** unchanged. Each condition that meets its threshold adds one signal. The page counts the checks that fired, stayed within their threshold or lack data. **All checks with thresholds** lists each one with its value, threshold and sample. The number of checks grows with the repositories and the limits of the selection. Thresholds use values before display rounding.

| Comparison signal | Minimum in **each** period | Threshold against the previous period |
| --- | --- | --- |
| Median cost per task | 10 delivered tasks with known cost | At least 1.3 times the previous median. |
| Phase time | 10 deliveries with positive elapsed time in that phase and a known value for comparison | Median at least 1.5 times the previous median and at least 5 minutes higher. |
| First-round approvals | 10 deliveries with a known first verdict | Below 75% and lower than before. |
| Average review rounds | 10 reviewed deliveries | At least 0.5 rounds higher. |

The hub checks coding, review, fix, conflict repair, limit pause, After Ready, CI and merge separately. With quiet hours on, After Ready and merge use adjusted times in both periods. A known adjusted zero counts if elapsed time was positive.

| Other signal | Minimum sample | Threshold |
| --- | --- | --- |
| Conflicts | 10 deliveries | At least 10% had a conflict repair. |
| Failed CI after Ready | 10 deliveries with a pass or failure after Ready | At least 10% had a failure, even if CI later passed. |
| Escalations | 10 finished tasks with known escalation counts, including unmerged tasks | At least 10% had an escalated run. |
| Test time | Complete timing in at least 10 distinct deliveries and at least half of all coding and fix steps | Tests take at least 40% of the measured step time. |
| No eligible tasks | 24 hours of factory running time in one repository | At least 30% of all slot time was free for this reason. |
| Blocked by merges | 24 hours of factory running time outside quiet hours in one repository | At least 20% of slot time outside quiet hours was free for this reason. |
| Weekly limit | Latest reading at or before the current time per provider and group, at most 30 minutes old, with a known reset, an active window and at least 10% used | The limit is used up, or at the average rate since the window began usage will reach it before reset. |

Slot signals show affected and total slot hours. The same hourly estimate applies to running time and both slot times outside quiet hours. Zero total slot time yields no share or signal. With quiet hours off, both checks use all hours.

The weekly signal uses the latest reading regardless of the period length. It shows the used share, reading time, projected limit time, reset time and how many hours early the limit would arrive. A limit that is used up reads `limit already reached` with its reset time instead of a projection.
