# Dashboard sections and mobile navigation

Status: implemented by the [dashboard sections change](../../openspec/changes/archive/2026-12-27-dashboard-sections/proposal.md). This page is the design record; [README.md](README.md) describes the shipped dashboard.

The implementation differs from the text below in these points:

- Pace is computed in Go when the page is rendered, not in the client. Neither view stores it.
- Waiting PRs stay on Now below the slots and appear only when there are any. Open tasks are on the History Tasks tab above the finished tasks. All-time totals and the task usage table are in the details block of Usage.
- The status filter offers All, Succeeded, Failed and Other.
- The breakdown covers the last seven UTC days from `aggregates.last_7_days`. Data that is not collected yet reads zero with `no data yet`; see [missing-data.md](missing-data.md).

Interactive prototype: https://claude.ai/artifact/AiNtnaTwCKrDt6puYzMJic (artboard "App prototype — Now / History / Usage"). It switches between a desktop view and a 390 px mobile view.

## Why

The dashboard is one long page. On a phone, the things a developer checks most often (slots and provider limits) compete with long history and usage tables. With live updates every 5 seconds, a long page also makes it harder to keep scroll and focus stable.

## Sections

The page splits into three sections. They are client-side views of the same server-rendered document, like task pages today, so both views keep working offline and the live update contract stays unchanged.

| Section | Contents |
| --- | --- |
| **Now** (default) | Needs attention (only when something does), active slots, provider limits, and a short Today summary with a link to Usage. |
| **History** | Task outcomes and Release outcomes distribution bars at the top, then two tabs: Tasks (finished task history with the status filter All, Succeeded, Failed and Other) and Release outcomes (versions). |
| **Usage** | Daily trend for cost or tokens (switchable), then the Provider / Model / Role breakdown with coverage. |

Task pages stay as they are and open from any section.

## Navigation

- Desktop and tablet: a segmented control in the header with Now, History and Usage. The selected section has `aria-current="page"`.
- Narrow screens (below 700 px): the same three items move to a bottom bar that stays visible at the bottom of the viewport. Each item has a glyph and a label and is at least 44 px high.
- The selected section lives in the URL fragment, e.g. `#view=history`, so reload and the back button work. It joins the view state that survives a live swap, next to the usage tab, filter and sort.

## Now

- **Needs attention**: an amber block that appears only when a PR needs the owner, a slot waits on a provider or a provider window is ahead of pace. The first line counts and links the PRs that need the owner. Each other line names the slot or provider, the reason and the time it resumes or the projected limit time. Without problems the block is absent, not empty.
- **Active slots**: on a phone each slot is one row with the task link (`#id`), title, status chip and elapsed time. A waiting slot adds one line with the reason and the countdown. Free slots collapse to one line. The stage rail stays on the desktop card and on the task page, which also has the worker, branch and log path. The live progress message is only in `/api/status`: task pages never contain free text from an agent.
- **Provider limits**: one row per provider or model group (agy reports Gemini and Claude/GPT groups separately). Each row shows the used percentages of the 5-hour and weekly windows that the provider reports, a bar for the 5-hour window, or else the weekly one, with a tick for elapsed time in the window, and the reset time. A paused group turns amber and shows the retry countdown. The paused state replaces today's separate pause banner.
- **Today**: runs by outcome, cost and tokens with coverage, average step duration.

## History

- The `History` title and the tabs share one row below the distribution bars. There is no visible `Finished tasks` heading and no `Latest update first` label.
- Two distribution bars at the top, above the tabs, visible on both tabs. They have no visible total line:
  - Task outcomes: one entry per task, so retries add runs, not tasks. Legend: succeeded, failed, escalated, interrupted, waiting, running.
  - Release outcomes: one entry per milestone release, so retries add attempts, not releases. Legend: released, failed, escalated, in progress.
- Both legends keep zero counts. Zero-count outcomes get no bar segment.
- A task row does not expand. Its number and title open the task page, which has what the row no longer shows: runs, steps, usage, retry causes and log paths.
- The Release outcomes tab shows one card per version, the same on wide screens and phones, and a card does not expand. It has the tag, linked to the GitHub Release, and the state chip (a published version reads `released`); the number of merged pull requests with the first five numbers as plain text; the escalation reason; and one line with the milestone, publication date and time from the first merge. Only a version with a failed attempt counts its attempts there, linked to the latest run. Attempts not assigned to a version are one line below the cards.
- On a phone the task table becomes a list: number and status chip, title, then stage, provider, start, duration, cost and pull request on one line. A task without a title has no empty line. There is no sort button.

## Usage

- The daily trend uses `aggregates.by_day`. Partial days carry `◐`, and one line under the bars gives the coverage.
- A breakdown row has the short cost, a bar and one line with steps, average duration, short token counts and coverage. The full cost is in the tooltip. Merge waits appear only under Role.
- Cache and reasoning tokens, all-time totals and task usage are in one closed details block at the end.

## New data needed

| Need | Note |
| --- | --- |
| Provider limit windows | Per provider or model group: used percent, window length and reset time for the 5-hour and weekly windows, plus when the value was read. Codex reports them in its rate-limit snapshot, Claude Code in the `rate_limit_event` records of its headless stream, agy through `agy usage --json`. A missing window means no data, not 0%. |
| Pace projection | Derived from used percent and elapsed window time. Not stored. |

Everything else in the prototype maps to fields listed in the README's data table.
