# Design

## Context

The writer of each factory stores `run.json` and `events.jsonl` per run and holds the tasks (`CycleOutcome`) in memory. A task groups all runs that deliver one issue. The hub reads `state.json` and `limits.json` of every repository every 2 seconds and computes nothing from runs.

## Goals / Non-Goals

**Goals:** show where money, tokens, quota and time go, and what changed against the period before. Keep unknown values visible. Reuse the task rules of the repository dashboard. Keep factories unaffected by the hub.

**Non-Goals:**

- Questions and answers through the hub. That needs a hub that writes and knows who answers, so it is a separate change.
- Use of providers outside factories, such as interactive sessions.
- Estimated prices for providers that report no cost. The roadmap tracks cost calculation under 0.0.16.
- Notifications, configurable thresholds, export and publishing to a site.
- Time or tokens per kind of file. Providers report both per execution, not per edit.

## Decisions

### Count delivered tasks, not runs

A figure per task covers all runs of the task, from its first start to its merge. A run that was interrupted and then continued is not a loss. In the analyzed data 10 of 11 unsuccessful runs with a reported cost belonged to a pull request that was merged later.

A task belongs to the UTC day of its merge. A task that ended without a merge counts separately, on the day it ended.

### Two totals

Figures per task describe the tasks delivered in the period. Totals by provider, model and role describe all agent work done in the period: they use the day a step finished and include release archives, unfinished tasks and failed tasks. The two do not add up to each other, so the page labels them `Delivered tasks` and `All agent work`.

### Two files, written by the factory

| File | Content | Written |
| --- | --- | --- |
| `daily.json` | One record per UTC day, at most the newest 90: running time, slot time, limit use, and agent usage by provider, model and role | At most once a minute and at stop |
| `tasks.json` | One record per finished issue task of the last 90 days | At start and when its content changes |

Both are versioned and replaced atomically. A failed write is repeated at the next heartbeat. Agent usage and task records are always rebuilt from the run records, so they cover earlier runs after the first start of a new version. Slot time and limit use exist nowhere else. A crash loses about a minute of them. A damaged `daily.json` is replaced. A file of a newer version stays untouched, and nothing is recorded in it.

Alternatives:

- **Journals of every change.** They need rules for open intervals, restarts, damaged lines and compaction. Periods consist of whole days, so daily sums are enough.
- **Reading all run records in the hub.** The hub would repeat the recovery and grouping rules and could disagree with the dashboard of the factory. The change `cloud-publishing` rejected this for the same reason.

### Slot time

In continuous mode the writer adds the time since its last step to the state of each configured slot. The states are `working`, `waiting for merge`, `paused` and `free`, with the slot rules of the overview. Work outside slots does not count. `--once` and a separate `resume` add no slot time.

- **Clock.** The elapsed time comes from the monotonic clock. A gap of more than one minute, such as a suspended machine, is not counted. The part since midnight UTC goes to the new day, the rest to the day before.
- **Stop.** After a stop signal, or after a quarantined slot ends dispatch, free slots no longer count. Busy slots count until their work ends.
- **Slot count.** It can change only at a restart. The sums are slot hours, so they need no correction.

All free slots share one reason, the first that applies:

| Reason | Meaning |
| --- | --- |
| `paused` | The coder's provider is paused |
| `pr_limit` | The limit of open pull requests is reached |
| `blocked_by_merge` | An otherwise eligible task waits only for issues whose Ready pull requests this factory watches until their merge |
| `unknown` | The last discovery failed or has not finished, or a task was deferred because its data could not be read |
| `blocked` | Other open issues block an otherwise eligible task |
| `no_tasks` | No other task is eligible: the queue is empty, or its tasks are in progress or wait for a label, an approval or a retry |

The scheduler has the blockers after a discovery, and the writer knows which runs wait for a merge. No further GitHub call is made. A blocker in another repository, a Draft or a pull request that this factory does not watch counts as `blocked`. The last four reasons describe the last discovery and hold until the next one.

### Limit use is a lower bound

The writer uses the readings that it accepts for `limits.json`. For each provider, model group and window, a day record holds the observed increase in points:

- The first reading of a day only sets the starting share. It is never below the highest share already seen in the same window.
- A later reading adds what exceeds the highest share of its window. A fall adds nothing.
- A window is new when its reset time is more than one hour later than before. It counts from zero. A smaller shift or a missing reset time does not open a window.

Use before the first reading of a day and between the last reading and a reset stays unknown. A day with fewer than two readings is unknown.

Factories on one account see the same increases, so the hub takes the largest value of each day over all repositories and adds up the days. No value counts use of another day, so the result is `observed use, at least`. It includes use outside the factories, so the page does not divide it among tasks. It assumes one account per provider. The hub cannot check that, so the page says it.

### Task records

A record exists for each issue task that the History of the dashboard would list without its limit: neither active nor waiting. A resumed task therefore disappears from the file until it ends again. Release archives have no record. A merge that the existing reconciliation finds later updates the record. That reconciliation does not check a pull request again after it confirmed its closure.

Each record says whether the dashboard still lists the task. The hub then links to its task page, otherwise to its pull request.

### Each moment has one phase

Step durations can overlap and leave gaps, so their sum is not the delivery time. The time from the first start to the merge is split into phases that do not overlap. When several apply, the first row wins:

| Phase | Time |
| --- | --- |
| Coding, review, fix, conflict repair | An agent works in this role. A repair of failed CI is a fix. |
| Limit pause | A recorded pause of the task's provider |
| After Ready | From Ready until a repair starts, the pull request closes or it is merged. A restart does not end it. |
| Other | Everything else, such as preparation, publication or time between two runs |

The last wait after Ready, the one that ends with the merge, is split into CI and merge at the first passed CI of the merged head. This needs the head in the merge evidence, which the snapshot of the pull request already contains. The split is known only when one run observed both the start of this wait and that result. Otherwise only the whole wait is known.

A run stores each limit pause with its start and end, also when a stop ends it. If the end is missing after a crash, or an older version wrote a run, the pause of the task is unknown and its time stays in Other.

### Command time

The runner measures the observed time of an agent's commands from the arrival of their start and end events, paired by call ID within one step. The step stores the sums for `tests`, `checks` and `other` and the number of test commands.

- Categories come from a fixed list of common test and lint programs. A command that matches several gets the first category in this order. The command text is not stored.
- Each moment counts once. When commands overlap, the first category in this order gets it.
- A command that moves to the background counts until its tool returns.
- An event without its pair adds no time and marks the step as partial. So does an event that is too large to read.

Claude and Codex report both events. For other providers the value is unknown.

### Change size

After publication and after each push the host counts added and deleted lines between the merge base and the published head, by path: code, tests, documentation and other files. It reads commits, not the checkout, so a released slot does not matter. A renamed file counts only its changed lines, under its new path. A binary file has no lines.

The count is stored with its base and head. It is the size of the task only if that head was merged. If the head is missing locally or someone else pushed the last commit, the size is unknown. Lines are a hint about the work, not a measure of effort, and the page says so.

### Review rounds

Rounds are logical rounds as in #458: a retry or a `resume` of the same round adds none. The count comes from reviewer steps, as in the dashboard, so it includes rounds during `resume`. Verdicts come from recorded rounds. Until #539 is done, a `resume` records no verdict. A task whose first round has no recorded verdict is left out of the first-round approvals.

### Computation

| Package | Responsibility |
| --- | --- |
| `internal/store` | Write and decode the two files |
| `internal/fleet` | Read them in a loop of their own, with the existing change check and safe shared reading |
| `internal/stats` | Compute figures, comparisons and signals from values. No I/O, HTTP or HTML. |
| `internal/hub` | Render the page |

The overview never waits for statistics. `daily.json` may have 4 MiB and `tasks.json` 16 MiB. A larger or damaged file makes only the figures of its repository unknown. After one failed read the last values stay, as with `limits.json`.

### Median and 90th percentile

One pull request that waits overnight dominates an average. Cost and time per task therefore show the median and the 90th percentile (nearest rank). A cost counts only if every agent step of the task reports one.

### Comparisons

A period is the last 7 or 30 UTC days, including the unfinished current day. Only medians, shares and averages are compared with the period before, never sums. Shares change in percentage points, other figures in percent. If the earlier value is zero, the page shows both values without a percentage.

Each figure has its own start of recording. The files store it, and the day of the repository's first run. Cost, tokens, delivery time and review figures come from existing run records. Slot use, command time, change size, limit pauses and the CI split start with the version that records them. A figure is compared only if every repository that worked in the earlier period recorded it from the start of that period or from its own first run.

### Signals

A signal is a fact with its numbers, not a diagnosis. Signals use the selected period and repositories. The number in the overview uses 7 days and all repositories.

| Signal | Sample | Condition |
| --- | --- | --- |
| Cost per task | Delivered tasks with a known cost | Median at least 1.3 times the earlier one |
| Phase time, for each phase except Other, and for CI and merge | Delivered tasks with a known time above zero in it | Median at least 1.5 times the earlier one and at least 5 minutes higher |
| First-round approvals | Delivered tasks with a known first verdict | Share below 75% and lower than before |
| Review rounds | Delivered tasks with a review | Average at least 0.5 higher than before |
| Weekly limit | Newest reading of a provider group, at most 30 minutes old | The existing pace projection reaches the limit before the reset |
| No eligible tasks | Slot time of one repository | At least 30% has the reason `no_tasks` |
| Blocked by merges | Slot time of one repository | At least 20% has the reason `blocked_by_merge` |
| Conflicts | Delivered tasks | At least 10% had a conflict repair |
| Failed CI after Ready | Delivered tasks with a passed or failed CI result | At least 10% had a failed one |
| Escalations | All finished tasks | At least 10% had an escalated run |
| Test time | Coding and fix steps of delivered tasks with complete command time | Tests take at least 40% of their duration |

The first four compare two periods and need at least 10 tasks of their sample in each. Conflicts, failed CI and escalations need at least 10 tasks. Slot signals need 24 hours of running time of that repository. Test time needs at least 10 tasks with a measured step, and complete command time in at least half of the coding and fix steps of all delivered tasks.

The thresholds are constants. They are starting values, and the maintainer reviews them after the first weeks. Signals do not change `Needs attention` in the overview, because that list is for things that stop work now.

### Page

`/statistics` uses the styles, theme and refresh of the overview. Its address keeps the period and the repository. From top to bottom:

1. Five figures with their change: cost per task, delivery time, first-round approvals, review rounds per reviewed task and working share of slot time.
2. Signals.
3. Time by phase and use of slot time.
4. Repositories side by side.
5. All agent work by provider, model and role: tokens, reported cost and steps, with the observed use of the weekly limits.
6. Share of test time, and shares of changed lines in code, tests, documentation and other files, with their change.
7. The five most expensive and the five slowest delivered tasks, with links.

The last list leads from a number to its cause.

### Local only

Statistics, the link to them and the number of signals appear only in the local page. The planned change `cloud-publishing` sends the overview from an allowlist and has no route for statistics. Whichever change ships second adds a test that the published data contains none of them.

## Risks / Trade-offs

- Few tasks make comparisons noisy → signals have minimum samples, and every figure shows its count.
- Reported cost is an estimate at API prices, also for a subscription → the page labels it and shows limit use next to it.
- Providers without a cost look cheap → they show `unknown`, never zero, and are left out of cost comparisons.
- Repositories with different accounts of one provider hide part of the limit use → the page states the assumption, and the view of one repository uses only its own readings.
- Unknown test programs count as `other` → the test share is a lower bound.
- Old runs lack new measurements → they stay unknown and fill up as tasks are delivered.
- `tasks.json` cannot be written until the factory stops → the hub shows the earlier records until the next start.
- Task titles are visible to anyone who can reach the hub, also of tasks that left the dashboard's history → the hub already shows issue titles at the same address.

## Migration Plan

All new fields and files are optional. An older hub ignores them. A new hub shows a repository of an older factory as `no data yet`. A rollback needs no cleanup.
