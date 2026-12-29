# Design

## Context

The writer of each factory stores `run.json` and `events.jsonl` per run and holds the tasks (`CycleOutcome`) in memory. A task groups all runs that deliver one issue. The hub reads `state.json` and `limits.json` of every repository every 2 seconds and computes nothing from runs.

## Goals / Non-Goals

**Goals:** show where money, tokens, quota and time go, and what changed against the period before. Keep unknown values visible. Reuse the task rules of the repository dashboard. Keep factories unaffected by the hub.

**Non-Goals:**

- Questions and answers through the hub. That needs a hub that writes and knows who answers, so it is a separate change.
- Use of providers outside factories, such as interactive sessions. The change [`session-usage`](../../session-usage/proposal.md) adds it.
- Estimated prices for providers that report no cost. The roadmap tracks cost calculation under 0.0.17.
- Notifications, configurable thresholds, export and publishing to a site.
- Time or tokens per kind of file. Providers report both per execution, not per edit.
- Separate schedules for weekends, holidays or vacations.

## Decisions

### Count delivered tasks, not runs

A figure per task covers all runs of the task, from its first start to its merge. A run that was interrupted and then continued is not a loss. In the analyzed data 10 of 11 unsuccessful runs with a reported cost belonged to a pull request that was merged later.

A task belongs to the UTC day of its merge. A task that ended without a merge counts separately, on the day it ended.

### Two totals

Figures per task describe the tasks delivered in the period. Totals by provider, model and role describe all agent work done in the period: they use the day a step finished and include release archives, unfinished tasks and failed tasks. The two do not add up to each other, so the page labels them `Delivered tasks` and `All agent work`.

### Quiet hours

The hub accepts `--time-zone <IANA name>` and `--quiet-hours <HH:MM-HH:MM>` after `hub`, like `--ui`. By default it uses the server's local time zone and applies no quiet hours. An empty zone name and `Local` are invalid.

The same local clock interval applies each day. It includes its start and excludes its end. An end earlier than the start wraps past midnight. Classify each UTC instant by its local clock time. A skipped clock hour adds no elapsed time, and both occurrences of a repeated hour count if they fall in the interval.

The hub applies the setting at read time. Factories record times in UTC. Days, periods and task membership stay in UTC, including when a wait spans more than one day or period.

### Two files, written by the factory

| File | Content | Written |
| --- | --- | --- |
| `daily.json` | One record per UTC day, at most the newest 90. It holds running time and slot time by UTC hour, limit use, and agent usage by provider, model and role. It also holds the result of the last `tasks.json` write. | Once a minute, also without changes, and at stop |
| `tasks.json` | One record per finished issue task of the last 90 days | At start and when its content changes |

Both are versioned and replaced atomically. A failed write is repeated at the next heartbeat. Agent usage and task records are always rebuilt from the run records, so they cover earlier runs after the first start of a new version. Slot time and limit use exist nowhere else. A crash loses about a minute of them. A damaged `daily.json` is replaced. A file of a newer version stays untouched, and nothing is recorded in it. For `tasks.json` this counts as a failed write.

Alternatives:

- **Journals of every change.** They need rules for open intervals, restarts, damaged lines and compaction. UTC hour sums retain the time of day needed to group slot time later.
- **Reading all run records in the hub.** The hub would repeat the recovery and grouping rules and could disagree with the dashboard of the factory. The change `cloud-publishing` rejected this for the same reason.

### Outdated files

`state.json` shows when a factory last worked, because every version updates its `heartbeat_at`. The data of a repository is outdated if one of these is true:

- `daily.json` is more than 5 minutes older than `heartbeat_at`.
- `daily.json` does not confirm that the last write of `tasks.json` succeeded.

This detects an older factory after a rollback and failed writes. If `daily.json` is more than a minute old, the writer first writes `tasks.json` if it changed, then `daily.json`, then `state.json`. It keeps this order at start and at stop, so a stopped factory does not look outdated. A failed write does not hold back `state.json`.

The hub leaves a repository out of all figures, comparisons and signals of both periods if its data is outdated, if one of the two files is missing, or if `state.json` or one of them cannot be used, for example because it is damaged or too large. Its row says `recorded until <time>`, `no data yet` or another reason. The page says how many repositories it counts.

The next start of a version with statistics brings the repository back, because tasks and agent usage are rebuilt from the runs. At start the writer compares the two times of the previous process in the same way. It marks the UTC days between them as incomplete. Slot time and limit use that nobody recorded on these days stay unknown, and the coverage shows the days.

### Slot time

In continuous mode the writer adds the time since its last step to the factory running time and to the state of each configured slot. The states are `working`, `waiting for merge`, `paused` and `free`, with the slot rules of the overview. Work outside slots does not count as slot time. `--once` and a separate `resume` add no running time or slot time.

- **Clock.** The elapsed time comes from the monotonic clock. A gap of more than one minute, such as a suspended machine, is not counted. The writer splits time at UTC hour boundaries, including midnight. It places each interval from the preceding wall clock reading and starts the next interval at the current reading. Hours already recorded keep their dates after a correction. The file omits hours and states without time. Daily totals are sums of the hourly records.
- **Stop.** After a stop signal, or after a quarantined slot ends dispatch, free slots no longer count. Busy slots count until their work ends.
- **Slot count.** It can change only at a restart. The sums are slot hours, so they need no correction.

All free slots share one reason, the first that applies:

| Reason | Meaning |
| --- | --- |
| `paused` | The coder's provider is paused |
| `pr_limit` | The limit of open pull requests is reached |
| `blocked_by_merge` | An otherwise eligible task waits only for issues whose Ready pull requests this factory watches until their merge |
| `unknown` | The last discovery failed or has not finished, a task was deferred because its data could not be read, or the Draft state of a watched pull request that blocks a task is not known |
| `blocked` | Other open issues block an otherwise eligible task |
| `no_tasks` | No other task is eligible: the queue is empty, or its tasks are in progress or wait for a label, an approval or a retry |

The scheduler has the blockers after a discovery, and the writer knows which runs wait for a merge. The Draft state comes from the latest snapshot that the watcher of the pull request has read anyway. It is not known until the first snapshot after a start. No further GitHub call is made. A blocker in another repository, a Draft or a pull request that this factory does not watch counts as `blocked`. The last four reasons describe the last discovery and hold until the next one.

### Limit use is a lower bound

The writer uses the readings that it accepts for `limits.json` and that have a used share. A reading with only a reset time does not count. For each provider, model group and window, a day record holds the observed increase in points:

- The first reading of a day only sets the starting share. It is never below the highest share already seen in the same window.
- A later reading adds what exceeds the highest share of its window. A fall adds nothing.
- A window is new when its reset time is more than one hour later than before. A smaller shift or a missing reset time does not open a window.
- A new window counts from zero only if an earlier reading that counts for the same UTC day had the reset time of the window before. Only then is it certain that the reset happened on this day. Otherwise the first reading of the new window only sets the starting share and adds nothing.
- `RecordLimits` receives the start of a request and runs after its end. If the two are on different UTC days, the day of the reading is unknown. It then only updates the highest share of its window. It adds no points and counts for neither day.

Use before the first reading of a day and between the last reading and a reset stays unknown. A day with fewer than two readings is unknown.

Factories on one account see the same increases, so the hub takes the largest value of each day over all repositories and adds up the days. No value counts use of another day, so the result is `observed use, at least`. It includes use outside the factories, so the page does not divide it among tasks. It assumes one account per provider. The hub cannot check that, so the page says it.

### Task records

A record exists for each issue task that the History of the dashboard would list without its limit: neither active nor waiting. A resumed task therefore disappears from the file until it ends again. Release archives have no record. A merge that the existing reconciliation finds later updates the record. That reconciliation does not check a pull request again after it confirmed its closure.

Each record says whether the dashboard still lists the task.

### Each moment has one phase

Step durations can overlap and leave gaps, so their sum is not the delivery time. The time from the first start to the merge is split into phases that do not overlap. When several apply, the first row wins:

| Phase | Time |
| --- | --- |
| Coding, review, fix, conflict repair | An agent works in this role. A repair of failed CI is a fix. |
| Limit pause | A recorded pause of the task's provider |
| After Ready | From a confirmed start until a repair starts, the watcher sees the pull request in Draft, or the pull request closes or is merged. A restart does not end it. |
| Other | Everything else, such as preparation, publication, time after a return to Draft or time between two runs |

A wait after Ready has a confirmed start in two cases:

- The run recorded that the factory opened the pull request as Ready or made it Ready.
- The run waits for the merge again after a repair that left the pull request Ready. Without a handoff of the slot, no second Ready is recorded here.

A recovered run writes a Ready milestone at its own start. This is an observation of an open pull request, not a transition, and confirms no start. If an earlier run recorded the start of the wait, the wait continues through the restart. If a wait has no confirmed start, its time stays in Other, and the task's time after Ready is unknown and marked.

The watcher reads the Draft state in every snapshot anyway. When it sees a Draft, the run records the end of the wait. The time in Draft and the time until a new confirmed start belong to Other, except agent work and limit pauses. If the factory makes the pull request Ready again, this is an ordinary confirmed start. If a person does it, the factory has no confirmed start. The task's time after Ready and its split are then unknown, and an earlier passed CI is not used.

Only the wait that ends in a merge supplies the CI and merge figures. It uses the merged head from the merge evidence. The split is unknown unless one run recorded both the confirmed start and the CI pass.

A run stores each limit pause with its start and end, also when a stop ends it. If the end is missing after a crash, or an older version wrote a run, the pause of the task is unknown and its time stays in Other.

### Human waits within phases

Human waits stay in their phases. Agent work, CI, recorded provider pauses and factory retries take precedence. The factory stores each known wait's reason and UTC endpoints in `tasks.json`. For an unknown wait it stores the outer UTC bounds if known.

- **Merge.** Each confirmed [wait after Ready](specs/run-telemetry-store/spec.md#requirement-human-wait-after-ready) starts with the same run's last CI result for its head. A pass at the start makes the whole wait a merge wait with zero CI time. Otherwise the first pass during the wait in that run starts the merge wait. Without a recorded owner, merge wait counts as human wait.
- **No pass.** Only a repair in the same run can confirm zero human wait. The last CI result for that head must be `failed` or, for a conflict repair, `pending`. Otherwise human wait is unknown from the last non-passing observation in the wait (or the confirmed start) to the end of the wait. The same bounds apply if a restart separates the start from the first recorded pass.
- **Draft.** Apply the Ready rules until the watcher sees a Draft outside repair. Human wait is then unknown until the next confirmed Ready start, or until merge or closure if none follows. A return to Draft during a repair is factory work.
- **Escalation.** Count time in Other from the end of the escalated run to the next run of the same task. Without a next run, human wait is unknown, bounded by the run end and the merge or closure when known.

The factory records when a conflict repair starts. It has no timestamp for the conflict itself. After CI passes, human wait therefore includes time a conflicting PR spends waiting for the provider to resume or a slot to become free.

The factory records no CI result for a cancelled workflow or `action_required`. If `pending` remains the last result and a conflict repair ends the wait in the same run, the factory counts zero human wait even though the actual wait is unknown.

### Time outside quiet hours

Subtract only human wait during quiet hours from delivery time. For After Ready, subtract only the overlap within that phase. A wait entirely within quiet hours has zero time outside them. If an unknown wait has missing bounds or could overlap quiet hours, the affected adjusted values are unknown. With quiet hours off, use elapsed times.

For slots waiting for merge and free slots with `blocked_by_merge`, show elapsed slot hours and slot hours outside quiet hours. For a UTC hour partly in quiet hours, multiply its recorded time by the fraction outside quiet hours and label the result as an estimate. Daily totals alone leave the adjusted value unknown.

### Command time

The runner measures the observed time of an agent's commands from the arrival of their start and end events, paired by call ID within one step. The step stores the sums for `tests`, `checks` and `other` and the number of test commands.

- Categories come from a fixed list of common test and lint programs. A command that matches several gets the first category in this order. The command text is not stored.
- Each moment counts once. When commands overlap, the first category in this order gets it.
- A command that moves to the background counts until its tool returns.
- An event without its pair adds no time and marks the step as partial. So does an event that is too large to read.

Claude and Codex report both events. For other providers the value is unknown.

A step is complete if its provider reports commands, its version records them and no event is missing or unreadable. A complete step without a command has a measured zero.

The share of test time is the summed test time divided by the summed duration of the complete coding and fix steps of the delivered tasks. Other steps enter neither sum. The page and the signal use the same share. The page shows how many of these steps and tasks it covers.

### Change size

After publication and after each push the host counts added and deleted lines between the merge base and the published head, by path: code, tests, documentation and other files. It reads commits, not the checkout, so a released slot does not matter. A renamed file counts only its changed lines, under its new path. A binary file has no lines.

The count is stored with its base and head. It is the size of the task only if that head was merged. If the head is missing locally or someone else pushed the last commit, the size is unknown. Lines are a hint about the work, not a measure of effort, and the page says so.

### Review rounds

Rounds are logical rounds as in #458 and on the task page: a retry or a `resume` of the same round adds none, and a recorded round counts even if its reviewer never started. The grouping rule moves from `internal/dashboard` to `internal/store`, so that both use the same one. The dashboard shows the same as before. Verdicts come from recorded rounds. Until #539 is done, a `resume` records no verdict. A task whose first round has no recorded verdict is left out of the first-round approvals.

### Computation

| Package | Responsibility |
| --- | --- |
| `internal/store` | Write and decode the two files |
| `internal/fleet` | Read them in a loop of their own, with the existing change check and safe shared reading |
| `internal/stats` | Compute figures, comparisons and signals from values. No I/O, HTTP or HTML. |
| `internal/hub` | Render the page |

The overview never waits for statistics. `daily.json` may have 4 MiB and `tasks.json` 16 MiB. After one failed read the last values stay, as with `limits.json`. After a second one the repository is left out.

### Median and 90th percentile

One pull request that waits overnight dominates an average. Cost and time per task therefore show the median and the 90th percentile (nearest rank). A cost counts only if every agent step of the task reports one.

### Comparisons

A period is the last 7 or 30 UTC days, including the unfinished current day. Only medians, shares and averages are compared with the period before, never sums. Shares change in percentage points, other figures in percent. If the earlier value is zero, the page shows both values without a percentage.

Each figure has its own start of recording. The files store it, and the day of the repository's first run. Cost, tokens, delivery time and review figures come from existing run records. Slot use, command time, change size, limit pauses and the CI split start with the version that records them. A figure is compared only if every counted repository that worked in the earlier period recorded it from the start of that period or from its own first run. For figures that need the new version, neither period may contain an incomplete day.

Both periods use the hub's current quiet hours and time zone. Adjusted figures require coverage of the measurements used for the adjustment.

### Signals

A signal is a fact with its numbers, not a diagnosis. Signals use the selected period and repositories. The number in the overview uses 7 days and all repositories.

| Signal | Sample | Condition |
| --- | --- | --- |
| Cost per task | Delivered tasks with a known cost | Median at least 1.3 times the earlier one |
| Phase time, for each phase except Other, and for CI and merge | Delivered tasks with a known elapsed time above zero in it. With quiet hours set, merge and After Ready require a known adjusted time and include measured adjusted zero. | Median at least 1.5 times the earlier one and at least 5 minutes higher |
| First-round approvals | Delivered tasks with a known first verdict | Share below 75% and lower than before |
| Review rounds | Delivered tasks with a review | Average at least 0.5 higher than before |
| Weekly limit | Newest reading of a provider group, at most 30 minutes old | The existing pace projection reaches the limit before the reset |
| No eligible tasks | Slot time of one repository over all hours | At least 30% has the reason `no_tasks` |
| Blocked by merges | Slot time of one repository outside quiet hours | At least 20% has the reason `blocked_by_merge` |
| Conflicts | Delivered tasks | At least 10% had a conflict repair |
| Failed CI after Ready | Delivered tasks with a passed or failed CI result | At least 10% had a failed one |
| Escalations | All finished tasks | At least 10% had an escalated run |
| Test time | Complete coding and fix steps of delivered tasks | The share of test time is at least 40% |

The first four compare two periods and need at least 10 tasks of their sample in each. Conflicts, failed CI and escalations need at least 10 tasks. Test time needs complete steps in at least 10 different tasks. These steps must be at least half of all coding and fix steps of the delivered tasks.

`Blocked by merges` needs 24 hours of factory running time outside quiet hours. Apply the same fraction of each UTC hour to running time, blocked slot time and total slot time. A zero denominator yields no share or signal. `No eligible tasks` uses all hours for its 24-hour minimum and its share. Ordinary slot-use shares still describe all hours.

The thresholds are constants. They are starting values, and the maintainer reviews them after the first weeks. Signals do not change `Needs attention` in the overview, because that list is for things that stop work now.

### Page

`/statistics` uses the styles, theme and refresh of the overview. Its address keeps the period and the repository. From top to bottom:

1. Five figures with their change: cost per task, delivery time, first-round approvals, review rounds per reviewed task and working share of slot time.
2. Signals.
3. Time by phase and use of slot time.
4. Repositories side by side, each with its figures or the reason why it is left out.
5. All agent work by provider, model and role: tokens, reported cost and steps, with the observed use of the weekly limits.
6. Share of test time, and shares of changed lines in code, tests, documentation and other files, with their change.
7. The five most expensive and the five slowest delivered tasks, with links.

The last list leads from a number to its cause. Each row links to the pull request. If the record says that the dashboard lists the task, a second link points to its task page in the dashboard that the hub serves. This link is best effort: it may not open if the saved dashboard is missing or older than `tasks.json`. Only the pull request link is guaranteed.

The page shows the configured zone name or `server time` with the current UTC offset. It shows the quiet hours or says they are off. With quiet hours set, it pairs elapsed and adjusted delivery times and human waits.

Show a fixed list of [possible reasons for missing adjusted values](specs/fleet-statistics/spec.md#requirement-quiet-hours-on-the-page) next to coverage. The hub cannot identify the reason for each task.

### Local only

Statistics, the link to them and the number of signals appear only in the local page. The planned change `cloud-publishing` sends the overview from an allowlist and has no route for statistics. Whichever change ships second adds a test that the published data contains none of them. The test for the number of signals uses a number above zero.

## Risks / Trade-offs

- Few tasks make comparisons noisy → signals have minimum samples, and every figure shows its count.
- Reported cost is an estimate at API prices, also for a subscription → the page labels it and shows limit use next to it.
- Providers without a cost look cheap → they show `unknown`, never zero, and are left out of cost comparisons.
- Repositories with different accounts of one provider hide part of the limit use → the page states the assumption, and the view of one repository uses only its own readings.
- Unknown test programs count as `other` → the test share is a lower bound.
- Old runs lack new measurements → they stay unknown and fill up as tasks are delivered.
- An outdated repository is missing from the figures of both periods → its row shows the reason, and the page shows how many repositories it counts.
- Writes of both files fail in the last minutes before a stop → up to 5 minutes can be missing without a mark until the next start.
- Task titles are visible to anyone who can reach the hub, also of tasks that left the dashboard's history → the hub already shows issue titles at the same address.

## Migration Plan

All new fields and files are optional. An older hub ignores them. A new hub shows a repository of an older factory as `no data yet`, and after a rollback as `recorded until <time>`. A rollback needs no cleanup.
