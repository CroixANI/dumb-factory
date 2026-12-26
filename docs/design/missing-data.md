# Data the dashboard does not have yet

Hand-off for the change that collects this data. The dashboard design needs six values that the factory does not collect. Their format is defined in Go and in `GET /api/status`, and the page already draws them. Nothing fills them.

This page is self-contained. The decisions behind it are in `openspec/changes/dashboard-sections/design.md`.

## Rules for every item

- **Without data** the API reports `null`, no field or an empty list. It never reports a zero that was not measured.
- **On the page** an uncollected value is drawn as zero with the visible label `no data yet`. The label disappears when the field is filled. No template change should be needed.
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
| [Escalated releases](#3-escalated-releases) | History: release distribution and versions | `releases.counts.escalated`, `releases.versions[].state`, `releases.versions[].escalation_reason` | `store.ReleaseCounts`, `store.ReleaseVersion` |
| [Release milestone](#4-release-milestone) | History: release versions | `releases.versions[].milestone` | `store.ReleaseMilestone` |
| [Pull requests of a release](#5-pull-requests-of-a-release) | History: release versions, time from first merge | `releases.versions[].pull_requests` | `store.ReleasePullRequest` |
| [Usage breakdown of the last seven days](#6-usage-breakdown-of-the-last-seven-days) | Usage: breakdown | `aggregates.last_7_days` | `store.UsageWindow` |

Item 6 needs no new source: the factory already records everything it takes. Items 4 and 5 can be read from GitHub. Items 1 to 3 need a source or an event that does not exist in the factory today.

## 1. Provider limit windows

**Missing.** How much of the five-hour and weekly quota each provider, or each model group with its own quota, has used and when the window resets.

**Page meanwhile.** One row per configured provider with `5h 0% · wk 0%`, an empty meter and `no data yet`. No projection and no needs-attention entry. The provider status and pause facts on the row are real.

**Type.** `ProviderLimits` and `LimitWindow` in `internal/store/limits.go`, in `Snapshot.ProviderLimits` and `dashboard.Status.ProviderLimits`. Always a list, `[]` without data.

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
        {"kind": "weekly", "used_percent": null, "duration_seconds": 604800, "resets_at": null}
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
| `source` | Short ID of where the value was read. Optional. The IDs above are examples; none is fixed yet. |
| `observed_at` | When the provider reported the value. Not when the snapshot was built. |
| `windows` | At most one entry per `kind`. A window that the source does not report is left out or has `used_percent: null`. |
| `kind` | `5h` (`LimitWindow5h`) or `weekly` (`LimitWindowWeekly`). |
| `used_percent` | Used share, 0 to 100, or `null` when not reported. Convert sources that report the remaining share. |
| `duration_seconds` | `18000` or `604800` (`LimitWindow5hSeconds`, `LimitWindowWeeklySeconds`). |
| `resets_at` | Next reset, or `null` when unknown. |

`CloneProviderLimits` turns a negative, infinite or NaN percentage into `null` and caps values above 100, because JSON cannot encode NaN. It does not sort or remove duplicates. Keep one entry per provider and group, ordered by both.

**Pace is not missing.** `LimitWindow.Pace(observedAt, renderedAt)` computes the elapsed share, whether the window is ahead of pace and the projected limit time from these fields. Do not store or collect it.

**Path to the snapshot.** Add a limits input to `internal/store/writer.go`:

1. A field on `update`, a method such as `Writer.RecordLimits` and an `applyLimits` that replaces the entry with the same provider and group. Ignore a value older than the stored one.
2. In `Writer.publish`, replace the constant `ProviderLimits: []ProviderLimits{}` with `CloneProviderLimits` of the stored list.
3. Set `w.changed` only when something other than `observed_at` changed, as `sameReleaseOutcomes` does for release polls. Otherwise every read moves **Last data change**.

**Sources.**

| Provider | What the repository proves | Likely source, unverified |
| --- | --- | --- |
| `claude` | The headless stream sends `rate_limit_event`. `decodeClaudeRateLimit` in `internal/runner/quota.go` reads only `rate_limit_info.status` and `rate_limit_info.resetsAt` (Unix seconds) and returns a signal only for the status `rejected`. A later successful result clears the signal (`claudeDecoder.terminalResult` in `stream.go`). Test fixtures also contain the statuses `allowed` and `allowed_warning` and `rateLimitType: "five_hour"`, which the decoder ignores. No fixture contains a percentage. So this event yields a reset time and a rejected state today, not usage. | `rate_limits` in the status line input. The factory runs Claude Code headless, so first check that the status line runs in that mode. Also check whether newer `rate_limit_event` records carry a percentage. |
| `codex` | `codexDecoder` in `internal/runner/stream.go` reads `turn.completed` token usage. No fixture contains limits, and `detectQuota` has no Codex case. | The rate-limit snapshot of Codex. Check whether the headless JSON output the factory uses contains it. |
| `antigravity` | The ACP client in `internal/runner/acp/client.go` recognizes an exhausted quota (`providerQuota`) without a reset time, group or percentage. `usage_update` carries tokens and cost, not limits. | `agy usage --json`, expected to report Gemini and Claude/GPT separately. |

There are two ways to bring a value in. A value in the harness stream travels with the result: extend the decoder, then `Metrics` or the coder and reviewer results in `internal/runner`, and record it where `internal/delivery/telemetry.go` finishes a step. A value that needs its own command fits a throttled collector like `release.PublicationCollector`, started from `telemetry.outcomeSettler` in `main.go`.

**Open questions.**

- Does reading the limits consume quota or start a session? Which refresh interval is acceptable?
- Does a CLI report the state of the whole account, so that use outside the factory is included?
- Should limits survive a restart in a file, as `releases.json` does? A stored value is old but still shows its observation time.
- After how long is a value too old for needs attention? Today only a passed reset makes it out of date. A value from hours ago can show a projected time that has already passed.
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

## 3. Escalated releases

**Missing.** That a release was handed to a human, how many were, and why.

**Page meanwhile.** The release distribution and the Escalated tile show `0` with `no data yet`. No version has the escalated state or a reason. A version with that state and no reason would read `no escalation reason` with `no data yet`. All other release counts are real.

**Type.** `ReleaseCounts.Escalated`, `ReleaseStateEscalated` and `ReleaseVersion.EscalationReason` in `internal/store/release_outcomes.go`.

```json
{
  "counts": {
    "versions": 3, "published": 2, "failed": 0, "escalated": 1, "in_progress": 0, "unknown": 0,
    "recovered": 0, "attempts": 4, "failed_attempts": 2, "unassigned": 0, "ignored": 0
  },
  "versions": [
    {
      "tag": "release/0.0.6",
      "state": "escalated",
      "failed_attempts": 2,
      "attempts": [],
      "latest_at": "2026-12-24T17:40:00Z",
      "milestone": null,
      "pull_requests": null,
      "escalation_reason": "archive conflict needs human judgment"
    }
  ]
}
```

- `escalated` is a count of versions, or `null` while escalations are not collected. Once they are, report `0` when there are none.
- Each version has one state, so `versions` equals the sum of `published`, `failed`, `escalated`, `in_progress` and `unknown`.
- `escalation_reason` is a short sentence written by the factory. Never copy raw harness, workflow or GitHub text into it. It is absent for other states.
- The example leaves out the attempts and the uncollected fields of items 4 and 5.

**Path to the snapshot.** Release outcomes are rebuilt from a `ReleaseObservation` by `ReconcileReleases`. Add the observed escalations to that type, keep them in `mergeReleaseObservation` and `cloneReleaseObservation`, set the state in `settleVersion` and count it in `ReleaseCounts.add`, which now counts an unrecognized state as unknown. `releases.json` then keeps the observation. Check that `releaseLabel` and `releaseChip` in `internal/dashboard/releases.go` know the state.

**Likely source.** None exists. The factory has no release escalation:

- `Reconciler.failMilestone` (`internal/release/milestone.go`) logs a failure and retries after a growing delay of at most one hour. It never stops and records no event.
- `release.yml` runs outside the factory. A failed attempt gives the version the state `failed`.
- `finishArchive` (`internal/delivery/telemetry.go`) records an archive run as succeeded, failed or interrupted, never as escalated.
- The closest signals concern the archive PR. `reportArchiveConflict` (`internal/delivery/archive_delivery.go`) reports a conflict to a human, and a separate conflict repair run can end as escalated (`finishRepair` in `telemetry.go`). Neither is linked to a release version.

The prototype's example, a release notes check that fails twice, has no counterpart in the repository.

**Open questions.**

- When is a release escalated? One option: the factory asked for help on the archive PR. Another: a fixed number of failed publication attempts. The maintainer has to define it.
- What ends an escalation? A published release should win over an earlier escalation. A new attempt could return the version to `in_progress`.
- A milestone can be escalated before a tag, a release or a workflow run exists. The version would then need to be created from the milestone title.

## 4. Release milestone

**Missing.** The GitHub milestone a release version belongs to.

**Page meanwhile.** The version row reads `milestone 0` with no link. It shares one `no data yet` label with the fields of item 5: `0 PRs merged · milestone 0 · 0m from first merge`.

**Type.** `ReleaseMilestone` in `internal/store/release_outcomes.go`, in `ReleaseVersion.Milestone`. `null` while not collected or when no milestone matches.

```json
{"milestone": {"number": 6, "title": "release/0.0.7", "url": "https://github.com/owner/repo/milestone/6"}}
```

- `number` is the number in the milestone URL, not the API ID.
- `title` is the full title on GitHub. It can contain words after the tag.
- `url` must be a `https://github.com/` link. Pass it through `store.SafeLink`, as release links are.

**Path to the snapshot.** Collect it in `PublicationCollector.collect` (`internal/release/publications.go`) through a new method on `PublicationSource`. Add the milestones to `store.ReleaseObservation`, its merge and clone functions, and match them in `ReconcileReleases`.

**Likely source.** GitHub milestones, read with `gh`. `github.MilestoneInfo` and the listing in `internal/github/lifecycle.go` already hold number and title, but only for open milestones and without a URL. A published release has a closed milestone. Match by the first word of the title, the rule that `release.yml` and `ReleaseTagOf` use.

Archive runs already record `milestone` and `milestone_number` (`Telemetry.beginArchive`). They cover only milestones that had OpenSpec changes to archive.

**Open questions.**

- `null` cannot tell "not read yet" from "no such milestone", for example for a tag pushed by hand. Add a source to `ReleaseCoverage` if the page has to say which one it is.
- Which milestone wins if two titles start with the same tag? Leave it `null` rather than guess.

## 5. Pull requests of a release

**Missing.** The pull requests that a release contains and when they were merged.

**Page meanwhile.** The version row reads `0 PRs merged` and `0m from first merge` with `no data yet`. Once collected, an empty list reads `0 PRs merged`, and a time that cannot be derived reads `time from first merge unknown`.

**Type.** `ReleasePullRequest` in `internal/store/release_outcomes.go`, in `ReleaseVersion.PullRequests`.

```json
{
  "pull_requests": [
    {"number": 53, "url": "https://github.com/owner/repo/pull/53", "merged_at": "2026-12-26T10:24:00Z"},
    {"number": 57, "url": "https://github.com/owner/repo/pull/57", "merged_at": "2026-12-26T10:58:00Z"}
  ]
}
```

- `null` means not collected. An empty list means the release is known to contain none.
- List merged pull requests only, ordered by `merged_at` and then `number`.
- Report `null` after an incomplete read. A shortened list would look complete and could show a wrong first merge.

**Time from first merge** is derived and not stored: `release.published_at` minus the earliest `pull_requests[].merged_at`. It is unknown without a publication, without pull requests or when the result is negative.

**Path to the snapshot.** The same as item 4: `PublicationSource`, `ReleaseObservation`, then `ReconcileReleases`. `ReconcileReleases` must keep the difference between `null` and an empty list. `sameReleaseOutcomes` already treats the two as different.

**Likely source.** GitHub, by milestone: merged pull requests in the milestone, or the pull requests that closed its issues. `ArchivePR` and `PRSnapshot` in `internal/github` already read the milestone number of a pull request. The factory's own records are not enough: an issue run stores the milestone title and verified merge evidence, but pull requests made by people are missing.

**Open questions.**

- Which pull requests belong to a release? The ones assigned to the milestone, the ones that close its issues, or all merges since the previous tag? These lists differ.
- Does the archive pull request count?
- How many requests may one refresh spend? Closed milestones rarely change, so read a complete list once and keep it, as completed workflow attempts are kept.
- Does an incomplete read need its own coverage entry next to `releases` and `attempts`?

## 6. Usage breakdown of the last seven days

**Missing.** Usage by provider, model and role for the last seven UTC days. `aggregates.by_provider`, `by_model` and `by_role` cover all recorded history.

**Page meanwhile.** The breakdown shows the measured all-time data and says so. This is the one item without a zero or a `no data yet` label, because the numbers are real and only the period differs.

**Type.** `UsageWindow` in `internal/store/aggregate.go`, in `Aggregates.Last7Days`. `null` until it is computed.

```json
{
  "last_7_days": {
    "from": "2026-12-20",
    "to": "2026-12-26",
    "by_provider": [
      {
        "key": "claude",
        "usage": {
          "steps": 6, "duration_ms": 1770000, "avg_duration_ms": 295000,
          "input_tokens": {"total": 1290000, "measured": 4, "eligible": 6},
          "output_tokens": {"total": 94000, "measured": 4, "eligible": 6},
          "cache_read_tokens": {"total": null, "measured": 0, "eligible": 6},
          "cache_write_tokens": {"total": null, "measured": 0, "eligible": 6},
          "reasoning_tokens": {"total": null, "measured": 0, "eligible": 6},
          "cost_usd": {"total": 2.56, "measured": 4, "eligible": 6}
        }
      }
    ],
    "by_model": [],
    "by_role": []
  }
}
```

- `from` and `to` are inclusive UTC days. `to` is the day of `generated_at`, and `from` is six days earlier.
- The lists use the types, sort order and coverage rules of the all-time lists. `by_model` entries have `provider`, `model` and `usage`. The example leaves two lists empty for length.
- Lists are never `null` in a filled window. A period without work has empty lists.
- Durations are in milliseconds. Costs are in US dollars.

**Path to the snapshot.** No new input. `Aggregate` in `internal/store/aggregate.go` already visits every step of every recorded run and picks its day with `stepTime`. Give it the current time and add the steps of the window to a second set of maps, using the same deduplication by execution. The per-step totals for the seven days in `by_day` must match.

**Pitfall.** `Aggregate` runs only when a run changed (`Writer.rebuildRuns`). After midnight UTC the window must move even if no run changed, so check the day in `Writer.publish` too. Build a new `UsageWindow` each time, because snapshots share the pointer.

**Open question.** Should an idle factory publish at midnight? Today it publishes only on an update, so an idle dashboard keeps the days of its last snapshot. `Today` and the daily trend have the same limit.

## What is not missing

These parts of the design look new but use data that exists.

| Block | Source |
| --- | --- |
| Daily trend for cost and tokens | `aggregates.by_day[].usage`, one entry per UTC day with work. A day without an entry had no recorded work. It is not unknown. |
| Today: runs by outcome | `aggregates.by_day[].runs` for the UTC day of the snapshot. A run counts on the day it started. |
| Today: cost, tokens and average step | `aggregates.by_day[].usage`. A step counts on the day it finished, so a run that crosses midnight can add usage to a day without adding a run. |
| Coverage, such as `12 of 18 steps` | `measured` and `eligible` on every metric. An `unknown` cost is a measured metric without values, not missing collection. |
| Task outcome distribution | `tasks.counts`, one entry per task, including waiting and running |
| Release distribution apart from escalated | `releases.counts`. `unknown` is shown as unresolved. |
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
2. Settle the open questions that change behaviour: pausing by group (item 2) and the meaning of an escalated release (item 3).
3. Extend the store input and its clone and compare functions. Update the exact JSON tests in `internal/store/dashboard_contract_test.go` and `internal/dashboard/status_contract_test.go`.
4. Test a failed, partial and stale read of each source. None may produce a zero.
5. Check on the page that `no data yet` disappears for a measured zero.
6. Update [operations](../operations.md#dashboard) and remove the finished item from this page.
