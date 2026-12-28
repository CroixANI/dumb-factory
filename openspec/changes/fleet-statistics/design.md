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
- Tokens per kind of file. Providers report usage per execution, not per edit.

## Decisions

### Count delivered tasks, not runs

An indicator per task covers all runs of the task, from its first start to its merge. A run that was interrupted and then continued is not a loss. In the analyzed data 10 of 11 unsuccessful runs with a reported cost belonged to a pull request that was merged later.

A task belongs to the period in which it was merged. A task that ended without a merge counts separately, with its cost and tokens. It moves to the delivered tasks if it is merged later. Release archives are not tasks here. Their usage appears only in the totals by provider.

### The factory writes task records

The writer stores finished tasks in `tasks.json`: identity, title, pull request, times, phases, usage by provider, model and role, review rounds, conflicts, CI results after approval, escalations, command time and change size. It rewrites the file atomically when a finished task changes and once at start, so existing runs are included after the first start of a new version.

The alternative was to read all run records in the hub. The hub would repeat the recovery and grouping rules and could disagree with the dashboard of the factory. The change `cloud-publishing` rejected this for the same reason.

### Each moment has one phase

Step durations can overlap and leave gaps, so their sum is not the delivery time. The record splits the time from the first start to the merge into phases that do not overlap:

| Phase | Time |
| --- | --- |
| Coding, review, fix, conflict repair | An agent works in this role |
| Limit pause | The task waits for a paused provider |
| CI | From Ready until CI first passes on that head |
| Merge | From Ready and passed CI until the merge |
| Other | Everything else, such as preparation, publication or time between two runs |

When several apply, the first row in the table wins. If no CI result was observed, the whole wait counts as Merge and the CI phase is unknown.

### Histories

Both histories are JSONL files with one writer, like `provider-events.jsonl`. A reader skips a damaged line.

`limit-history.jsonl` gets a reading when a used share changes by at least one point, when a reset time changes or when the last entry is an hour old.

`slot-history.jsonl` gets an entry when the number of slots in a state changes. The states are `working`, `waiting for merge`, `paused` and `free`. Free slots have one reason, in this order:

| Reason | Meaning |
| --- | --- |
| `paused` | The coder's provider is paused |
| `pr_limit` | The limit of open pull requests is reached |
| `unknown` | The last discovery failed or has not finished |
| `blocked_by_merge` | A ready task waits for an issue whose pull request waits for a merge |
| `blocked` | Ready tasks exist, but other issues block all of them |
| `no_tasks` | No task is ready |

The scheduler already has these facts at the end of a discovery and makes no further GitHub call. Without them "free" would not say whether to write more issues, merge faster or split dependencies.

A crash leaves an open interval. At start the writer closes it at the last heartbeat in `state.json` before it replaces that file. Time without a running factory is not capacity.

The writer removes entries and task records older than 90 days when the factory starts. Two periods of 30 days need 60.

### Limits are shared, so the share per task is an upper bound

A provider account is used by all factories and by the operator's own sessions. The hub merges the readings of all repositories and sums the increases between two resets. It shows this as used points of the weekly limit, and per delivered task as `at most`. It cannot tell the sources apart and says so.

### Command time

The runner measures the time between the start and the end of an agent's command by arrival time and stores the sums in the step: `tests`, `checks` and `other`, with the number of test commands. Overlapping commands count once. Categories come from a fixed list of common test and lint programs. The command text is not stored.

Claude and Codex report both events. For other providers the value is unknown. A command in the background counts only until the tool returns.

### Change size

After publication and after each push the host counts added and deleted lines between the merge base and the head and groups them by path into code, tests, documentation and other files. The last count of a merged head is the size of the task. Lines are a hint about the work, not a measure of effort. The page says that, because usage per kind of file is unknown.

### Computation

| Package | Responsibility |
| --- | --- |
| `internal/store` | Write and decode the new files |
| `internal/fleet` | Read them with the existing change check and add them to the snapshot |
| `internal/stats` | Compute indicators, comparisons and signals from values. No I/O, HTTP or HTML. |
| `internal/hub` | Render the page |

The hub computes again only when a file or the UTC day changes. Statistics do not delay the overview.

### Median and 90th percentile

One pull request that waits overnight dominates an average. Cost and time per task therefore show the median and the 90th percentile. Totals stay available for shares. A median of cost uses only tasks whose executions all report a cost, and shows how many tasks that is.

### Signals

A signal is a fact with its numbers, not a diagnosis. Comparisons need at least 10 tasks with a known value in both periods. Slot signals need at least 24 hours of factory time in the period.

| Signal | Condition |
| --- | --- |
| Cost per task | Median at least 30% higher than before |
| Phase time | Median of tasks with this phase at least 50% and 5 minutes higher than before |
| First-round approvals | Below 75% and lower than before |
| Weekly limit | The existing pace projection reaches the limit before the reset |
| No ready tasks | At least 30% of slot time |
| Blocked by merges | At least 20% of slot time |
| Conflicts, failed CI after approval, escalations | Each in at least 10% of at least 10 tasks |
| Test time | At least 40% of the measured coding and fix time |

The thresholds are constants. They are starting values, and the maintainer reviews them after the first weeks. Signals do not change `Needs attention` in the overview, because that list is for things that stop work now.

### Page

`/statistics` uses the styles, theme and refresh of the overview. Its address keeps the period and the repository. From top to bottom:

1. Four figures with the change against the period before: cost per task, delivery time, first-round approvals and slot use.
2. Signals.
3. Time by phase and use of slot time.
4. Repositories side by side.
5. Providers and models: tokens, reported cost, steps and used limit points.
6. Test time and change size.
7. The five most expensive and the five slowest tasks, with links to their task pages.

The last list leads from a number to its cause.

## Risks / Trade-offs

- Few tasks make comparisons noisy → signals need 10 tasks, and every figure shows its count.
- Reported cost is an estimate at API prices, also for a subscription → the page labels it and shows limit points next to it.
- Providers without a cost look cheap → they show `unknown`, never zero, and are left out of cost comparisons.
- Unknown test programs count as `other` → the test share is a lower bound.
- Old runs lack new measurements → they stay unknown and fill up as tasks are delivered.
- Task titles are visible to anyone who can reach the hub → this is already true for the repository dashboards behind the same address.

## Migration Plan

All new fields and files are optional. An older hub ignores them. A new hub shows a repository of an older factory as `no data yet`. A rollback needs no cleanup.
