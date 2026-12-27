# Data the dashboard does not have yet

Hand-off for the change that collects this data. The dashboard design needs two values that the factory does not collect completely. Their format is defined in Go and in `GET /api/status`, and the page already draws them. Provider limit windows are filled for Claude, Codex and, when the operator lists it, Antigravity. Nothing fills the paused model group.

This page is self-contained. The decisions behind it are in `openspec/changes/archive/2026-12-27-dashboard-sections/design.md`.

## Rules for every item

- **Without data** the API reports `null`, no field or an empty list. It never reports a zero that was not measured.
- **On the page** an uncollected value is drawn as zero with the visible label `no data yet`. The label disappears when the field is filled. No template change should be needed. A limit window that a provider's reading does not contain is not drawn.
- **The exception covers only the fields below.** Cost, tokens, durations and counts that the factory measures keep `unknown`, `no data` and coverage.
- **A partial read is not a zero.** If a source reports a window without its percentage, set `used_percent` to `null`.
- **Times** are RFC 3339 in UTC. **Days** are `YYYY-MM-DD` in UTC (`store.DayLayout`). **Percentages** run from 0 to 100, not from 0 to 1.
- **Snapshots are immutable.** Build new slices and pointers for each change. Never write through a pointer that a published snapshot holds.
- **One goroutine writes.** A new input is a method on `store.Writer` that queues an `update`. `Writer.apply` stores it and `Writer.publish` copies it into the snapshot. `RecordReleases`, `applyReleases` and `WriteReleases` show the full pattern, including the file that survives a restart.
- **Collection never blocks** scheduling or rendering. Call programs directly, without a shell. Do not log or store raw provider output or credentials.
- Only repository facts are stated as facts here. Sources marked **unverified** come from the design specification. Check them against the installed CLI version first.

## Overview

| Item | Block that needs it | Field in `/api/status` | Go type |
| --- | --- | --- | --- |
| [Provider limit windows](#1-provider-limit-windows) | Now: Provider limits, Needs attention | `provider_limits[]` | `store.ProviderLimits` |
| [Paused model group](#2-paused-model-group) | Now: Provider limits, Needs attention, waiting slots | `providers[].groups` | `store.ProviderAvailability`, `dashboard.ProviderPause` |

The group of a pause needs an event that does not exist in the factory today.

## 1. Provider limit windows

**Collected.** The five-hour and weekly windows that Claude Code reports in its headless stream while it runs as coder or reviewer, in continuous mode, with `--once` and during `resume`. They cost no extra call. The windows of Claude and Codex, read in the background in continuous mode from `/usage` of the signed-in Claude Code and the App Server of the signed-in Codex CLI. The Claude call uses no model turn, needs a claude.ai login and may return values that Claude Code cached earlier. The windows of Antigravity, read in the same way with `agy usage --json`, only when `provider_limits.providers` lists it, because of the [account risk](../tool-setup.md#antigravity-limit-reads).

**Missing.** The windows of Antigravity while it is not listed.

**Page meanwhile.** A configured provider without a reading has a row with `5h 0% · wk 0%`, an empty meter and `no data yet`. No projection and no needs-attention entry. The provider status and pause facts on the row are real. A row with a reading shows only the windows that the reading contains and keeps it with its observation time. After 30 minutes without a new reading it is marked `stale`.

**Type.** `ProviderLimits` and `LimitWindow` in `internal/store/limits.go`, in `Snapshot.ProviderLimits` and `dashboard.Status.ProviderLimits`. Always a list, `[]` without data. The Antigravity entry in this example appears only when the provider is listed.

```json
{
  "provider_limits": [
    {
      "provider": "antigravity",
      "group": "claude-gpt",
      "label": "Claude/GPT",
      "source": "agy_usage",
      "observed_at": "2026-12-26T12:50:00Z",
      "windows": [
        {"kind": "5h", "used_percent": 100, "duration_seconds": 18000, "resets_at": "2026-12-26T13:04:00Z"},
        {"kind": "weekly", "used_percent": 88, "duration_seconds": 604800, "resets_at": "2026-12-29T00:00:00Z"}
      ]
    },
    {
      "provider": "claude",
      "source": "claude_rate_limits",
      "observed_at": "2026-12-26T12:50:00Z",
      "windows": [
        {"kind": "5h", "used_percent": 72, "duration_seconds": 18000, "resets_at": "2026-12-26T15:20:00Z"},
        {"kind": "weekly", "used_percent": null, "duration_seconds": 604800, "resets_at": "2026-12-29T00:00:00Z"}
      ]
    }
  ]
}
```

| Field | Rule |
| --- | --- |
| `provider` | The factory's provider name: `claude`, `codex` or `antigravity` (`internal/config`). The prototype writes `agy`; the data must not. |
| `group` | Stable lower-case ID of a model group with its own quota, such as `gemini` or `claude-gpt`. Absent when the provider has one shared quota. |
| `label` | Display name of the group. Optional. |
| `source` | Short ID of where the value was read. Optional. `claude_rate_limits` (`runner.LimitSourceClaudeStream`) is the Claude stream, `claude_usage` (`limits.SourceClaude`) the Claude usage command, `codex_rate_limits` (`limits.SourceCodex`) the Codex App Server. `agy_usage` (`limits.SourceAntigravity`) is `agy usage --json`. |
| `observed_at` | When the provider reported the value. Not when the snapshot was built. |
| `windows` | At most one entry per `kind`. A window that the source does not report is left out or has `used_percent: null`. The page does not draw a window that is left out, and draws a `null` share as `0%` with `no data yet`. |
| `kind` | `5h` (`LimitWindow5h`) or `weekly` (`LimitWindowWeekly`). |
| `used_percent` | Used share, 0 to 100, or `null` when not reported. Convert sources that report the remaining share. |
| `duration_seconds` | `18000` or `604800` (`LimitWindow5hSeconds`, `LimitWindowWeeklySeconds`). |
| `resets_at` | Next reset, or `null` when unknown. |

`CloneProviderLimits` turns a negative, infinite or NaN percentage into `null` and caps values above 100, because JSON cannot encode NaN. It does not sort or remove duplicates. The writer keeps one entry per provider and group, ordered by both, and drops windows of another `kind` and windows with neither a share nor a reset time.

**Pace is not missing.** `LimitWindow.Pace(observedAt, renderedAt)` computes the elapsed share, whether the window is ahead of pace and the projected limit time from these fields. Do not store or collect it.

**Path to the snapshot.** This path exists. A new source only has to call it:

1. `Writer.RecordLimits(provider, observedAt, entries)` in `internal/store/writer.go` accepts a reading without blocking. It replaces all entries of the provider. One reading per provider waits for the writer, outside the queue for run updates, so a burst is stored once with its newest reading. A reading older than the stored one is ignored, unless the stored time is later than the current time because the clock was corrected, and a window with neither a share nor a reset time is dropped. A reading without any remaining known window is not accepted.
2. `Writer.applyLimits` stores the waiting readings in `limits.json` and `Writer.publish` copies the list into the snapshot. `internal/store/limit_readings.go` holds the file format and the merge.
3. **Last data change** moves only when something other than `observed_at` changed.

For Claude, `decodeClaudeLimits` in `internal/runner/limits.go` reads each `rate_limit_event`. The `OnLimits` callback of the coder and reviewer passes the windows to `Telemetry.recordLimits` in `internal/delivery/telemetry.go`, which calls the writer during the run.

For a provider that needs its own command, `internal/limits` runs a throttled background collector. A new source is an `Adapter` in its own file and a line in the `adapters` map in `internal/limits/adapter.go`. It returns validated entries or a reason code. The collector handles the interval, time limit, backoff, log and writer.

**Sources.**

| Provider | What the repository proves | Likely source, unverified |
| --- | --- | --- |
| `claude` | Collected. `rate_limit_event.rate_limit_info.unifiedWindows` in the headless stream holds `five_hour` and `seven_day`, each with `utilization` (a fraction, 1 for a full window; rejected events also reported 1.01) and `resetsAt` (Unix seconds). Checked with Claude Code 2.1.346; the field is not documented. A window can be absent and is then unknown until the next event. A share above 1 is recorded as 100%. An event without any share, with a share above 2, which suggests another unit, or with a value of another type records nothing. `decodeClaudeRateLimit` in `internal/runner/quota.go` still decides alone about quota pauses. For an idle factory, `claude -p "/usage"` in safe mode returns `usage_report.rate_limits.limits[]`: `kind` `session` is the five-hour window and `weekly_all` the weekly one, `percent` is 0 to 100 and `resets_at` is an ISO time or null. Claude Code documents the report as experimental. It needs a claude.ai login. | None needed. |
| `codex` | Collected. `account/rateLimits/read` of `codex app-server` returns `rateLimitsByLimitId` with a `primary` and a `secondary` window per bucket, each with `usedPercent` (0 to 100), `windowDurationMins` and `resetsAt` (Unix seconds). Run with an account on codex-cli 0.177.3. The kind follows from the length only, because the weekly window can arrive as `primary` without a `secondary`. The bucket `codex` is the shared quota and another bucket is a group. No thread or turn starts. | None needed. |
| `antigravity` | Collected when listed. `agy usage --json` returns `command.data.groups[].buckets[]`, each with `id`, `window` (`5h` or `weekly`), `remaining_fraction` (0 to 1) and `reset_time`. Buckets `gemini-*` are group `gemini` and `3p-*` are `claude-gpt`; others are ignored. A missing share is unknown, and so is a missing, `null` or Unix epoch reset. Run with a consumer login on agy 1.6.4; the JSON is not documented. The ACP client in `internal/runner/acp/client.go` still recognizes an exhausted quota (`providerQuota`) without a reset time, group or percentage. | None needed. |

The collector does not run in the pass for GitHub outcomes, because a slow provider program would delay it.

**Open questions.**

- Does a CLI report the state of the whole account, so that use outside the factory is included?
- How are models mapped to a group ID? Item 2 needs the same mapping.
- What should happen to quota kinds without a field here, such as a separate weekly window per model? They need a new group or a new `kind`.

## 2. Paused model group

**Missing.** Which model group of a provider a pause affects. Today a pause always names a whole provider.

**Page meanwhile.** The pause appears on every row of the provider, which is correct today. Once `groups` is filled, only the rows of those groups show it, and a paused group without limit data gets a row of its own. The dashboard cannot say `antigravity Claude/GPT`. A missing group is not labelled `no data yet`, because no `groups` means that the pause covers the whole provider.

**Type.** `Groups []string` on `store.ProviderAvailability` (`internal/store/availability.go`), `dashboard.ProviderPause` (`internal/dashboard/providers.go`) and `dashboard.ProviderStatus` (`internal/dashboard/server.go`). The values equal `provider_limits[].group`. The field also reaches `providers` in `state.json`.

```json
{
  "provider": "antigravity",
  "groups": ["claude-gpt"],
  "status": "paused",
  "reason": "usage_limit",
  "reason_code": "quota",
  "observed_at": "2026-12-26T12:40:00Z",
  "next_attempt": "2026-12-26T13:04:00Z",
  "slots": [3],
  "cycles": ["cycle-145"]
}
```

**Path to the snapshot.** The group must be carried along the existing pause path:

1. `runner.QuotaError` (`internal/runner/quota.go`) and `runner.PauseEvent` (`internal/runner/pause.go`) get the group. `PauseCoordinator.quota` and `providerGate.markExhausted` (`internal/delivery/quota_pause.go`, used with `--once`) copy it.
2. `Telemetry.observePause` (`internal/delivery/telemetry.go`) copies it into `store.ProviderEvent` (`internal/store/providers.go`). That type has no `groups` field yet. Add it as optional, copy it in `cloneProviderEvent` and set `Groups` in `buildAvailability`. It is then stored in `provider-events.jsonl`.
3. `dashboardFeed.observePause` (`dashboard_wiring.go`) copies it into `dashboard.ProviderPause`. The live value replaces the snapshot value for the same provider.
4. `Telemetry.affectedBy` finds waiting work by provider only. It must also compare the group of the model in use, or it lists slots that are not affected.

Copies from `ProviderAvailability` and `ProviderPause` onwards are done.

**Likely source.** The failure that causes the pause. The ACP client checks that a `google.rpc.QuotaFailure` violation has a `subject` but discards it. Whether the subject names a model group is **unverified**. Otherwise derive the group from the configured model with the mapping from item 1.

**Open questions.**

- **The pause itself covers the whole provider.** `PauseCoordinator` keeps one state per provider and blocks every model of it. Filling `groups` without changing that would show one group as paused while all of them are blocked. Pausing by group changes scheduling and the `harness-rate-limit-pause` specification, so the maintainer decides first.
- Two groups can be paused with different deadlines. `PauseCoordinator`, `buildAvailability` and `dashboardFeed.providers` each keep one entry per provider, so one entry with two groups can hold only one deadline. Separate deadlines need one entry per provider and group everywhere.
- `slot_cards[].paused_by` and `slot_activity[].paused_by` name only the provider. The page can find the group through the `slots` of the provider entry. That is ambiguous once two entries name the same slot.
- Codex and headless Antigravity quota failures are treated as ordinary errors today, so these providers are never paused.

## What is not missing

These parts of the design look new but use data that exists.

| Block | Source |
| --- | --- |
| Daily trend for cost and tokens | `aggregates.by_day[].usage`, one entry per UTC day with work. A day without an entry had no recorded work. It is not unknown. |
| Usage breakdown of the last seven days | `aggregates.last_7_days` with `by_provider`, `by_model` and `by_role`. `from` and `to` are inclusive UTC days. |
| Today: runs by outcome | `aggregates.by_day[].runs` for the UTC day of the snapshot. A run counts on the day it started. |
| Today: cost, tokens and average step | `aggregates.by_day[].usage`. A step counts on the day it finished, so a run that crosses midnight can add usage to a day without adding a run. |
| Coverage, such as `12 of 18 steps` | `measured` and `eligible` on every metric. An `unknown` cost is a measured metric without values, not missing collection. |
| Task outcome distribution | `tasks.counts`, one entry per task, including waiting and running |
| Release distribution | `releases.counts`. `unknown` is shown as unresolved. |
| Escalated releases and their reason | `releases.counts.escalated`, version state and `escalation_reason` |
| Release tag, outcome, publication time and attempts | `releases.versions[]`. A published version has its tag and GitHub release. |
| Releases in the last seven days | `releases.versions[]` counted by `release.published_at`. The page omits the line unless release data is current and the list, which has the history limit, holds every version. |
| Slot title, task link, status and elapsed time | `slot_cards[]` |
| Reason and next attempt of a waiting slot | The entry in `providers[]` that lists the slot in `slots` |
| Provider status | `providers[]`. The status `unknown` means no evidence in this process. It is not missing collection. |
| Task history columns: stage, provider, start, duration and cost | `tasks.history[]` with `rail.last_stage`, `attempts[]` and `usage` |
| Pace and projected limit time | Computed at render time from item 1 |
| Last check | Client time of the last successful poll, live page only |

## Checklist for the collecting change

1. Verify each source against the CLI version in use and record a sanitized fixture.
2. Settle the open questions that change behaviour: pausing by group (item 2).
3. Extend the store input and its clone and compare functions. Update the exact JSON tests in `internal/store/dashboard_contract_test.go` and `internal/dashboard/status_contract_test.go`.
4. Test a failed, partial and stale read of each source. None may produce a zero.
5. Check on the page that `no data yet` disappears for a measured zero.
6. Update [operations](../operations.md#dashboard) and remove the finished item from this page.
