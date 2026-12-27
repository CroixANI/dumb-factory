# Design

## Context

Both views render one self-contained document from one snapshot. The live page polls `/api/status` and replaces `<main>`. Task history, release outcomes and task pages are already hidden parts of that document, addressed by the URL fragment. The visual reference is `docs/design/sections-and-navigation.md` with its prototype. The maintainer's decisions recorded here take precedence over both.

`Aggregates` covers all recorded history, with one entry per UTC day in `by_day`. The provider breakdown has no time range. The factory learns about provider quotas only when a call is rejected.

## Goals / Non-Goals

**Goals:** show current state first on every screen size. Keep every fact and control the dashboard has today. Fix the format of the missing data, so collection can be built without changing the page. Keep the offline report complete in one file.

**Non-Goals:** collecting provider limits or paused groups. The two pull requests of this change collect no release details or seven-day breakdown either; later ones add release milestones, pull requests, escalations and the breakdown. Changing scheduling or quota policy. Adding routes, dependencies or a frontend build.

## Decisions

### Sections in one document

Now, History and Usage are parts of the same server-rendered document, shown by fragment. Separate routes would break the single-file report and need a second refresh path. Switching sections needs no request.

| Address | Shows |
| --- | --- |
| none, `#view=now` or an unknown view | Now |
| `#view=history` | History, Tasks tab |
| `#view=history&tab=releases` or the older `#view=releases` | History, Release outcomes tab |
| `#view=usage` | Usage |
| `#task=<cycle_id>` | Task page |

`page`, `status` and `sort` stay parameters of the Tasks tab.

One `<nav id="sections">` in the header holds three links. Below the existing 700 px breakpoint CSS turns the same element into a fixed bottom bar with a glyph and label per item. A second navigation element would duplicate links for screen readers and could show a different selection. The header sits outside `<main>`, so a live update does not replace the bar.

### Nothing shipped is lost

| Today | After this change |
| --- | --- |
| Provider pause block | Row of the provider or model group in Provider limits, with status chip, reason, absolute next attempt, live countdown, provider reset, observation time, affected slots and cycles |
| Available, recovered and unknown providers | Status chip on their row |
| Waiting PRs | Now, below the slots, when there are any |
| Open tasks | History, Tasks tab, above the finished tasks |
| All-time cost, tokens, average step, physical runs and task usage table | Usage |
| Release tiles, coverage and stale or unavailable notices | History, Release outcomes tab |
| Snapshot observation time | Footer |

### Uncollected data is drawn as labelled zeros

The maintainer asked to see the complete layout before collection exists. A block that disappears without data cannot be reviewed or tested on a real screen, so the page draws the new fields as zeros. A bare zero would claim a measurement: `0%` used reads as a free quota. Each such value therefore carries the visible words `no data yet`, and it never triggers needs attention, a warning colour or a projection.

The exception covers only the fields listed under Data contract. Release milestones, pull requests and escalations are collected now. They keep the label while a version has no milestone or pull request list, and while the escalated count is not known. Cost, tokens, durations and counts that the factory measures keep their rules: `unknown` when no step reports a value, `no data` without steps, coverage next to partial sums.

The zeros exist only in the rendered page. `/api/status` and the snapshot carry `null`, an absent field or an empty list, so an API client never receives an invented value, and the page can always tell a collected zero from a missing one. When collection fills a field, its label disappears without a page change.

### Data contract

The types live next to the existing store models. The first two pull requests add no writer input, parser or CLI call. Later pull requests collect release milestones, pull requests, escalations and the seven-day breakdown, described below.

| Need | Field | Without data |
| --- | --- | --- |
| Limit windows per provider or model group | `provider_limits[]` | `[]` |
| Model group of a pause | `groups` on `providers[]`, `availability[]` and the providers in `state.json` | absent, meaning the whole provider |
| Escalated releases | `releases.counts.escalated`, state `escalated`, `escalation_reason` on a version | count `null` until archive PR holds were checked once; reason absent unless escalated |
| Release milestone and pull requests | `milestone`, `pull_requests` on a version | `null` when not collected or not known; an empty list means the milestone holds no merged PR |
| Usage of the last seven days | `aggregates.last_7_days` | `null` without a snapshot or its time, and from builds that did not collect it; a collected week without work has empty lists |

- The new objects are optional additions, so schema versions stay the same. Snapshots and release outcomes are rebuilt in memory and never read back. `groups` reaches `state.json`, and the later collection keeps milestones and escalations in `releases.json`. Both readers ignore unknown fields, and files without the new fields still load.
- The time from the first merge to publication follows from `pull_requests[].merged_at` and the publication time. It is not stored.
- Percentages are normalized when limits are copied into the status: a value that is not a finite, non-negative number becomes `null` and a value above 100 becomes 100. JSON cannot encode NaN, so one bad reading would otherwise stop the whole status response.
- The breakdown shows `last_7_days`. A snapshot without it shows the all-time breakdown, labelled as all recorded history. The trend uses the measured `by_day` data and needs no new field.

### Usage of the last seven days

This collection comes in a later pull request. It needs no new source or stored record: `Aggregate` already visits every step of every recorded run.

- The window holds the snapshot's UTC day and the six days before it. A step belongs to the day it counts on in `by_day`, so the totals agree.
- The provider, model and role lists use the types, sort order, coverage and execution deduplication of the all-time lists. A week without work has empty lists.
- The writer rebuilds the window when a run changes and when it publishes on a new UTC day. No timer publishes at midnight: the window moves with the next snapshot, as Today and the trend do.

### Release milestones and pull requests

This collection comes in a later pull request than the two that this change delivers. The existing background collector reads GitHub with read-only `gh` REST calls at most every 10 minutes.

- A version's milestone is the one whose title has the tag as its first word. With no match or two matches, the milestone and its pull requests stay `null`: guessing could show the wrong release.
- The pull requests are the merged ones assigned to the milestone, the archive pull request included, ordered by merge time. Pull requests that only closed an issue of the milestone are left out. Assigning them on GitHub adds them.
- One refresh lists all milestones once and reads at most 5 matching milestones, one list each. A completely read milestone is not requested again while its state, issue counts and close time are unchanged.
- A failed or partial read never yields an empty or shortened list. If a changed milestone cannot be read again, its list is `null` until a read succeeds. If the milestone listing fails, the last complete data stays.
- `coverage` gains `milestones` and `pull_requests`, so an API client can tell an unread milestone from a missing one. They do not affect `releases.state`.
- The time from the first merge stays derived by the page.

### Release escalations

The factory had no release escalation, so the maintainer defined it. A version that is not published is escalated in two cases. Its open archive pull request carries `automation-stopped` or `needs-human-review`, which is a hold. Or the factory failed to complete its milestone 5 times in a row, which is a stall. At the default `poll_interval` this is about 7.5 minutes of delays, so one transient error does not escalate a release. Retries continue.

- A publication, a closed milestone or a new publication attempt ends an escalation. A hold also ends with its label or with its pull request. A stall stays until one of the three, even if a later retry gets further, so the state does not flap between retries.
- A failed publication stays `failed`, and labels on task pull requests are ignored: neither hands a release to a human.
- Without a tag, release or workflow run the version comes from the milestone title.
- The reason is a fixed sentence of the factory. Raw GitHub or harness text could leak private output.
- The publication collector lists the open pull requests, one request per 100, only while a release milestone is open. Stalls come from the lifecycle reconciler and need no request. Without `auto_close_milestone` or with `--once` no stall occurs.
- `releases.json` keeps the escalations: milestone, title, reason code and time. The failure count stays in memory and starts again after a restart. Older files still load.
- `counts.escalated` is `null` until archive PR holds were checked completely once. A failed read keeps the last known holds. `coverage` gains `escalations`.

### Pace is projected in Go at render time

`sections-and-navigation.md` derives the projection in the client. This change computes it in Go while rendering, for three reasons. Go tests can cover the arithmetic and its edge cases, and the repository has no JavaScript test runner. Both views then show the same statement for the same snapshot. The result depends on when the value was observed, not on when someone opens a saved report.

For a window of length L that resets at R and a used percentage U observed at T:

- The window starts at R − L. The elapsed share is (T − start) / L.
- The window is ahead of pace when U is above the elapsed share, at least 10 and below 100. Below 10 percent the projection is mostly noise. At 100 percent there is nothing left to project.
- The projected limit time is start + (T − start) × 100 / U, shown only when it falls before R.
- A window whose reset time has passed at render time is out of date. It is never ahead of pace.
- Without a usable percentage, length or reset time, and for a value observed outside its window, there is no projection.

The projection is not stored and not part of the API, so a later correction needs no migration.

### Days are UTC

`by_day` groups by UTC day, so Today and the trend use UTC days and say so. Browser-local days would need per-step times in the page and would make the two views disagree.

### Proportions without inline styles

The Content Security Policy and the design rules exclude generated inline styles. Exact proportions use inline SVG rectangles with percentage attributes. The existing twentieth classes remain where they are precise enough.

## Risks / Trade-offs

- A reader may take a labelled zero for a measurement → the label is visible text next to the value, tests check it on every uncollected field, and measured metrics never use it.
- A value read long ago can look current → each row shows its observation time, and an expired window is marked out of date.
- Two model groups of one provider cannot be paused with different deadlines, because the pause state has one entry per provider → `docs/design/missing-data.md` lists this as an open question for collection.
- The breakdown and the trend cover seven days and the totals all recorded history → each names its period.
- Old links and saved tabs may point to `#view=releases` → the address stays supported.

## Migration Plan

Deliver in two pull requests: contract, sections and Now first, then History, Usage and the design documents. Between them, History and Usage keep today's content inside the new sections. Neither changes a stored record, so a rollback needs no cleanup. The later release collection adds optional data to `releases.json`, which older builds ignore. Archive this change after `group-dashboard-attempts`, which introduces the requirements it modifies.

## Open Questions

Sources, refresh rates and stale-data rules for each value that is still missing are listed in `docs/design/missing-data.md`. They do not affect the page.
