# Dashboard design system: Factory Panel

Design reference for the dumb-factory dashboard (`internal/dashboard`). The live page and the offline report both use Factory Panel. The binary embeds the tokens and component classes from `internal/panel/factory-panel.css`, which must equal `factory-panel.css` here without the `.demo-bar` rule. A test checks that the two files match. Change both together. Block layout rules, such as the sections, the bottom bar, limit rows, the trend, the breakdown and narrow-screen rows, live in `internal/dashboard/dashboard.css` and use only these tokens. Provider limit rows live in `internal/panel/limits.css`, because the overview of all factories (`internal/hub`) shows them too.

## Contents

| File | What it is |
| --- | --- |
| `factory-panel.css` | Tokens (dark and light themes) and component classes. No dependencies, system fonts only. |
| `components.html` | Static component library, with `factory-panel.css`, `limits.css` and `dashboard.css` inlined. Open it from disk: no network requests. It has a live example and copyable HTML for each dashboard component, taken from rendered output, including both forms of the section navigation and the phone slot rows. |
| `missing-data.md` | Hand-off for data the dashboard shows but the factory does not collect, or collects only in part: exact formats, how each value reaches the page, likely sources and open questions. |
| `sections-and-navigation.md` | Design record of the Now, History and Usage sections, the bottom bar and provider limits, with the deviations of the implementation. |
| `section-surfaces.md` | Design record of the Now surfaces: bordered sections with alternating backgrounds, tinted slot and provider tiles, the pull request link next to the issue on a slot and the short limit rows of phones, and the task page, with the deviations of the implementation. |

Interactive prototype of the redesign (dark and light, six demo states) and the design canvas: https://claude.ai/artifact/AiNtnaTwCKrDt6puYzMJic. The prototype shows demo data and is not normative. Where it differs, this README, `components.html` and the rendered templates describe the shipped dashboard.

## Principles

- An instrument panel, not a marketing page. Near-black (or warm white) ground, 1px hairlines, radius 0.
- Monospace for anything a machine wrote: IDs, paths, numbers. System sans for prose.
- Colour only marks state, and every state also has a glyph and a word (`✓ succeeded`, `‖ waiting`).
- A metric always shows its coverage: `$4.87 · measured on 12 of 18 steps`. The exceptions are the cost in a task row of History and, on a task page, the tokens and the cost of a review or execution tile: when every step is measured, the coverage moves to the `title` and, for a History row, the task page. `unknown` is italic and muted and is never shown as `$0.00`. Empty history says `no data`.
- Now is the first screen: what needs attention, then active slots, waiting PRs, provider limits and a short Today summary. History and Usage are separate sections.
- Data the factory does not collect yet is drawn as zero with the visible label `no data yet`, never as a measurement. The exception covers only the fields in [missing-data.md](missing-data.md) and an escalated release count without a value. A release card without a milestone or PR list shows `no data yet` in their place, without a zero. A limit window that a provider's reading does not contain is not drawn. An uncollected value triggers no warning colour, projection or attention line, and `/api/status` reports `null`, no field or an empty list. Measured metrics keep `unknown`, `no data` and coverage.
- Days are UTC and the page says so where it names a day.
- Read-only: section and task navigation, tabs, filters, sorting, pages, the trend switch, expanding task page details, the theme switch and copying only.
- Pages fit screens from 360 CSS pixels wide. Up to 340 pixels they also drop explanations, zero counts of Today and the provider and start of a finished task row. Task pages keep the task facts. States, warnings, coverage and `no data yet` always stay. Wide tables and stage rails scroll inside their own block, never the page.
- Charts draw only measured per-day data. They have no axes or external libraries, keep the value next to each bar and mark partial coverage.

## Theme

Without a stored choice the theme follows `prefers-color-scheme`, also when the system theme changes while the page is open. `data-theme="dark"` or `data-theme="light"` on `<html>` forces one. The server-rendered HTML never sets `data-theme`. Only the theme script does.

- The `theme-switch` template renders the `#theme-switch` icon button at the end of the header in both views. The header sits outside `<main>`, so the button stays on task pages and live updates never replace it. It shows a moon in the dark theme and a sun in the light theme. CSS picks the icon with the same selectors as the token blocks. The script keeps `title` and `aria-label` naming the action, e.g. `Switch to light theme`.
- A click forces the other theme and stores `light` or `dark` in `localStorage` under `dumb-factory.theme`. Other stored values are ignored. When storage is unavailable or throws, the switch still works until the page is reloaded.
- `theme.js` runs in its own inline `<script>` at the end of `<head>` and applies the stored choice before the body renders, so the wrong theme never flashes.
- The button is `--target` wide and high and uses the shared focus outline.

The token blocks come in a fixed order: `:root,[data-theme="dark"]` (the default), `[data-theme="light"]`, then `@media (prefers-color-scheme:light){:root:not([data-theme="dark"])}` with the same values as the forced light theme. Every colour outside these blocks is a token reference.

## Template integration

`template.html` holds the header, footer, task pages and shared pieces. `now.html`, `history.html` and `usage.html` hold one section each. Go views decide text, state and glyphs.

- `blocks` renders `now-page`, `history-page`, `usage-page`, `task-pages` and `footer` inside `<main>`. The header and the connection banner sit outside it. The Live badge, the hidden Connection lost badge and banner, and `data-last-check` exist only in the live page; the offline file shows the Offline snapshot badge. The footer names the snapshot observation time, the last data change and telemetry health.
- Status colour comes from a class, e.g. `class="chip is-{{.Status}}"`, always with a glyph and a word. No inline colours, no `style=` attributes and no `template.HTML`. Exact proportions use inline SVG with percentage attributes.
- `{{template "no-data-yet"}}` is the only label for uncollected data (`.no-data-yet`). `compact.go` formats short amounts. Token counts have three significant digits everywhere, such as `950`, `1.5K`, `26.5M` or `3.12B`, with the exact number in the `title` (`270,768,051`). Now and the trend show cost with two decimals (`<$0.01` for a smaller non-zero sum). Task pages and History task rows show the short cost with the full amount in the `title`; task pages repeat it in their details. The all-time totals and the breakdown keep the full cost. `/api/status` always has exact numbers.
- Both views render the same blocks. The offline page has no timers or requests; only the live page adds countdowns (`.ticker[data-deadline]`). Both views show times in the browser's local time when scripts run (`localize.js`) and keep UTC days.

### Sections and addresses

`nav#sections` in the header holds three links (`data-section`, `data-page-link`) with `aria-current="page"` on the open section. Each section is a `.page` with `data-page` `now`, `history` or `usage`; all but the open one are `hidden`, so switching needs no request and the offline report stays one file. Below 700 px CSS turns the same element into a fixed bottom bar with a glyph (`◉`, `≡`, `▤`, hidden from screen readers) and a label per link, at least 56 px high with safe-area padding, and pads the page so nothing hides under it.

| Address | Shows |
| --- | --- |
| none, `#view=now` or an unknown view | Now |
| `#view=history` | History, Tasks tab |
| `#view=history&tab=releases` or the older `#view=releases` | History, Release outcomes tab |
| `#view=usage` | Usage |
| `#task=<cycle_id>` | Task page |

`page`, `status` and `sort` are parameters of the history address and are replaced in place, so browser back leaves History in one step. `pages.js` opens the matching section, keeps a scroll position per section, and on return restores it and focuses the link that was followed. Clicking the open section does nothing.

### Now

- Each section of Now is a surface with a 1px border and its own background, 12 px apart: `#active` and `#today` on `--band`, `#waiting` and `#limits` on `--bg`, `#attention` on `--warn-bg` with a `--warn` border. Slots, waiting PRs and limit rows are `--tile` tiles without a border, a waiting slot and a paused row are on `--warn-bg`, and a free slot is a dashed `--line-soft` outline with muted text. Today has plain metrics. These rules are in `dashboard.css`, so the limit rows of the overview keep their look. See [section-surfaces.md](section-surfaces.md).
- `#attention` appears only while a slot waits for a provider or a limit window is ahead of pace, and is absent otherwise. `li[data-attention="slot"]` names the task, provider, reason and resume time and links to the task page; `li[data-attention="limit"]` names the row, window, used share and projected limit time.
- `#active` shows `busy / slots` and one `article.slot` per configured slot with `data-state` (`running`, `is-waiting` or `is-free`), rendered by the `slot` template from `slot_cards` with the stage rail. A waiting card adds `.slot-wait` with provider, reason and resume time. Occupied cards carry `data-cycle`. Elapsed time carries `data-since` for the live counter.
- On phones the sections lie on `--gutter` with 12 px margins and the tiles are 8 px apart. A busy slot shows the task link (`.row-task`), the pull request link (`.row-pr`, `PR #59 ↗`, 44 px high, no pull request status), status chip, title, elapsed time and the wait line. Workflow details, the rail and the Task page link are hidden. Each free slot is its own tile with `Slot N`, the `○ free` chip and one sentence. Waiting PR cards put the same link after the task link. The task page keeps everything.
- `#waiting` follows the slots and appears only when a PR waits for merge. It states how many wait and uses the same card and rail.
- `#limits` has one `li.limit` per provider or model group (`data-provider`, `data-group`, `data-status`), and replaces the former provider pause block. A row shows the used percentages of the windows that its reading contains, 5-hour before weekly, an SVG meter for the 5-hour window, or for the weekly window when the reading has no 5-hour one, with a tick at the elapsed share, reset and observation times, and the provider status chip (`✓ available`, `✓ recovered`, `‖ paused`, `↻ probing`, `? unknown`). A window ahead of pace or full turns the meter amber and names the projected limit time; a passed reset reads `out of date` and `window ended`. A reading more than 30 minutes old at snapshot time adds the word `stale` once, beside the row name (`.limit-old`), while `out of date` stays on each window whose reset has passed. A stale row keeps its percentages, reset and observation times but has no tick, projected limit time, amber meter or needs-attention line, also at 100%; a pause on it shows and highlights as usual. A row without a measured percentage is never stale. A paused or probing row (`.limit-paused`, `data-reason`, `data-retry-at`) adds the reason, the next attempt time and countdown, the provider reset and observation times, and the affected slots and cycles. On phones a row keeps the name, percentages, meter and one short line (`.limit-short`): the reset of the 5-hour window, or of the weekly window when the reading has no 5-hour one or its reset time is unknown; for a window ahead of pace, that window's reset and projected limit time in the warning colour; for a paused or probing row, the status chip, next attempt and countdown. `window ended` of another window is added to the line, and `stale`, `out of date` and `no data yet` stay. The other facts of the row are hidden. A contained window without a used share reads `0%` with `no data yet`. A row without a reading of a known window shows both windows as `0%` with one `no data yet` and an empty 5-hour meter. A pause without groups covers every row of its provider. The pace rules are in [operations](../operations.md#dashboard).
- `#today` covers the snapshot's UTC day (`.today-day`): runs by outcome, cost, tokens in and out with coverage and the average step, from `aggregates.by_day`. A day without steps reads `no data`. Its link opens Usage. Phones use two columns.

### History

- `.distributions` stands above the tabs on both of them, as bordered cards with the explanation under the heading on every width. `#task-counts` counts tasks, so retries never add entries; `#release-distribution` counts release versions. Bar segments use `share-1`…`share-20` and only non-zero outcomes; legends keep zeros (`data-outcome`, `data-count`). `unknown` tasks and `unresolved` releases appear only when present. Unavailable release data shows no counts; stale data names the last complete read. The escalated release count reads `0` with `no data yet` until archive PR holds were checked completely once.
- `.seg[role="tablist"]` holds Tasks (default) and Release outcomes (`data-history-tab`, `data-history-panel`, arrow, Home and End keys).
- Tasks: `#tasks` lists open tasks (In progress, Waiting for merge) above `#history` and is left out when there are none. The status filter (`data-filter` `all`, `succeeded`, `failed`, `other`, where Other is every other outcome) applies to the task outcome, and `#history-sort` sorts by start time, unknown starts last. Both apply to every retained task before the script cuts pages of `data-page-size` rows (10) with `#history-pager`; a button at either end uses `aria-disabled` and keeps focus. `#history-position` between them reads `1–10 of 50`; phones hide it visually and keep it for screen readers, so both buttons stay on one line. The caption with the number of retained tasks stands below the filters. Each task is a `div.task` with `data-key`, `data-cycle` and, when finished, `data-group`. It does not expand. Its number and title form one link to the task page (`a.history-name`), so a keyboard and a screen reader meet one stop; a task without a cycle has no link, and `inferred` stays beside the name. The list drops the `[Task]: `, `[Feature]: ` and `[Bug]: ` prefixes of the issue templates; other pages and `/api/status` keep them. Desktop rows are columns Task, Stage, Status, Provider, PR, Started, Duration and Cost, with only the chip under Status and a muted dash without a pull request. Phones drop the column labels except Started and show the number with the chip, the title and one monospace line of facts that ends with `PR #57` and may wrap. The name and the pull request link are at least 44 px high. The start is short (`data-short`, `Dec 26, 11:52 AM`, with the year only when it is not the current one) and the `title` has the full time. The duration reads like `4m 12s`, with `so far` while the task is open. The cost is short with the full amount in the `title` and shows coverage only when some steps are not measured.
- Release outcomes: `#releases` has the unavailable or stale notice (`#release-state`), the seven-day caption (`#release-recent`, shown only when the count is exact), `#release-limit` when not every version is shown, the muted line `#release-attempts-partial` (`Publication attempts are incomplete: earlier failures may be missing.`) while the attempts are read only partly, or are stored but were never read completely and the latest read failed, and `#release-list` with one `article.release` per version (`data-key`, `data-tag`, `data-state`). A card is bordered, does not expand and is the same on wide screens and phones. Its first line has the tag, linked to the GitHub Release when the address is known, and the state chip (`released` for a published version) with `↻ recovered`; `prerelease` and `draft` stay beside the tag. Below are the merged PR count with the first five numbers as plain text (`36 PRs merged: #57, #55, #54, #53, #52 and 31 more.`), the escalation reason of an escalated version and one monospace line with the milestone (title in the tooltip), the short publication date and the time from the first merge. That line counts attempts only when one failed (`2 attempts · 1 failed`), as a link to the latest run, or reads `attempts unknown`. A missing PR list, milestone or escalation reason reads `no data yet` without a zero. `.release-unassigned` is one muted line with the number of attempts without a version and a link to the latest one. Links are at least 44 px high on phones.

### Usage

- `#trend` covers the seven UTC days ending on the snapshot day. A `Cost` or `Tokens` switch (`data-trend-metric`, `aria-pressed`) shows one of two `data-trend-panel` charts: the seven-day total with coverage, and one SVG bar per day with the value above it. A day has `data-state` `nowork`, `nodata`, `unknown`, `partial` (hatched, `◐`) or `complete`. Tokens are input plus output.
- `#usage` is the Breakdown: Provider, Provider / model and Role tabs (`data-usage-tab`, `data-usage-panel`), each a `ul.breakdown` with a cost bar (`fill-0`…`fill-20`), values and coverage per row. Unreported keys read `(unknown)`. Its `.period` names the days of `aggregates.last_7_days`, or says `all recorded history` for a snapshot without them.
- `#summary` holds the All-time totals (physical runs, cost, input and output tokens, average step) and `#task-usage` the table of All tasks, Attributed to PRs and Unattributed. A metric reads `measured on M of N steps`, `partial,` in amber, `unknown` when no step reports it and `no data` without steps.

### Task pages

`#task-view` holds one hidden `article.task-page` per retained cycle (`data-task-page`, `data-key="page:<cycle_id>"`) and `#task-missing`. Task links come from needs attention, slot cards and rows, waiting PRs, open tasks and history rows (`data-task-link`). `task.js` shows the page for the fragment, or the unavailable notice, never the current slot occupant. Every page and the notice carry a back link (`.task-back`, `data-back`) that names the section it was opened from (`← Now`, `← History` or `← Usage`) and returns through browser history.

Each page has four bordered `.task-block` sections (`data-task-block`), 12 px apart, on `--band` and `--bg` in turn, with `--tile` tiles (`.task-tile`) inside. The rules are in `dashboard.css`.

- `summary`: the back link, the status chip, the issue link and title, the wait of a paused slot, one line with the pull request, outcome reason, workflow, start and elapsed time, the stage rail drawn as 4px bars with labels, and the CI conclusion when known.
- `totals`: cost, tokens, steps and elapsed time as plain metrics (`data-total`). Cost is short, with the full amount in the `title`. Completely measured tokens keep their coverage in the `title`; partial and unknown coverage is always visible, and active steps read `active pending`. Below is **Where the time went**: an 8px SVG bar (`.time-bar`, hidden from screen readers) and the same parts as text (`data-time`). Code, or Archive for an archive, includes fixes and conflict repairs. Quota pauses come before a step starts, so they are never part of its duration. Zero parts have no segment, a very small part is widened to stay visible, and without data there is no bar. A part is a measured zero only when the stage rail, transitions and review rounds show that its work did not run. While the task runs, an open review round, or an entered review, fix or conflict repair, without an execution yet reads `pending`, next to the time of earlier steps when there is one. A round that never got an execution counts as work without a recorded step once it is no longer open. Work without a recorded step reads `unknown`, and makes the sum of agents and the quota pauses `unknown` or `partial, other steps not recorded`. Ready wait may overlap CI and review, so the page says that the parts need not add up to Elapsed. `tasktime.go` computes all of it.
- `reviews`: one tile per round (`data-review-round`, `data-outcome`) with reviewer, head, duration, cost, findings by severity and the review link. Escalation and fix lines appear only when there is one. A completely measured cost keeps its coverage in the `title`. Its coverage counts only executions that reported a cost, separately for reviews and fixes. The heading, the steps total and the rail show the same number of rounds, and a line such as `Details recorded for 1 of 2 rounds.` appears when some rounds have no tile. `reviewrounds.go` matches round records with review and fix executions, so a round known from only one of them still counts, and a tile covers every execution of its round, including those of resumed runs. A resumed run records no round details: when only an execution returned a verdict, the tile shows that verdict and its worker with `Findings not recorded`, and the verdict time reads `unknown`. A duration that some executions lack reads `partial, 1 of 2 steps timed`. A round without a verdict reads `in review` while the task runs and the round is current, and `no verdict` (`data-outcome="unknown"`) after that.
- `timeline`: one tile per execution (`data-execution`, `data-result`) with worker, start, duration and cost, and the run number when the task has several. A host step has no provider cost, and a merge wait says how long it waited. A log path is one line with an ellipsis, the full path in the `title` and a **Copy path** button. Two closed `details.task-more` follow: `page-transitions:<cycle_id>` with the ordered transitions (`data-loop` with `↻ loop` for a return to an earlier stage), the start and verdict time of each review round, and identifiers, and `page-records:<cycle_id>` with run counts, elapsed, worker and host time to the second, retry causes, the full usage table, pull requests and runs. The second one uses the `task-spend` template.

`copy.js` copies the recorded path with `navigator.clipboard`, or with a temporary `textarea` where that is missing or refused, such as on a phone over plain HTTP. `Copied` appears only after a success and is announced; a CSS animation ends it, so the offline report needs no timer. If both ways fail, the path opens in full and is selected. The label, the opened path and its selection survive live updates.

Transcript contents are never embedded.

Stage rail: `.rail-scroll` wraps one `ol.rail` that never wraps. Each `li.rail-stage.stage-<state>` has `data-stage`, `data-state`, a glyph and a hidden state word (`✓` done, `●` active, `‖` waiting, `○` pending, `✕` failed, `■` stopped, `–` skipped, `?` unknown), and the active one `aria-current="step"`. Counts `(N)` and `×N` show from two. `data-rail` and `data-focus` let the script reveal the focused stage and keep a manual scroll across updates.

## Verification

Go tests check the rendered markup and claim no visual verification. `internal/dashboard/full_snapshot_test.go` renders the offline report and the live page from one full snapshot: an occupied slot paused by its provider with two review rounds, free slots, a waiting PR, finished tasks with retries and an unmeasured cost, limit windows with a group, a window ahead of pace and a pause, release versions with a recovery, collected and uncollected facts and unassigned attempts, three usage tabs and a task page per retained cycle. The tests check that:

- Every section renders with data and no empty state. Both views produce identical waiting PRs, Today, open tasks, history, release outcomes, usage, totals, task pages and footer; needs attention, slots and limits differ only by the live countdown.
- Both pages are self-contained: one inline `<style>`, two inline `<script>` elements (the theme script in `<head>` and the page script), the embedded favicon as the only `<link>`, no external assets, fonts or `url(`, and remote links only to the repository on GitHub. The offline report has no timers or requests. The live page requests only `api/status` and `./`.
- The inline styles equal the embedded assets and contain the three theme selectors in order, the rendered HTML forces no theme, and every state class (`is-*`, `stage-*`, `fill-*`, `share-*`) has a rule.
- Every status chip and rail stage carries a glyph and a word, unknown cost reads `unknown`, and every table and rail sits inside its own scroll container.

The same checks reject deliberately broken pages, such as a remote stylesheet, an offline timer, a forced theme, an unstyled state class or a colour-only chip. Block-specific behaviour has its own tests next to each template. A maintainer checks rendering in both themes, at 360 pixels and on a wide screen, live behaviour and offline use in a browser before the release.

## Live update behaviour

1. Poll `GET /api/status` every 5s (`data-refresh`).
2. When `instance_id`, `repository` or `version` changes, fetch `GET ./`. `data-assets` on `<body>` is the fingerprint of the embedded styles, scripts and templates. If the fetched page has another one, the client calls `window.location.reload()` and changes nothing else; if that navigation does not happen, it tries again after 60s. With the same one it replaces only `<main>`, the header title, the `Last data change` value and the document title. The hub page follows the same rule with `GET /api/overview`, `instance_id` and `version`.
3. Before the swap the client keeps the open section or task, history tab, filter, sort and page, usage tab and trend metric, releases, runs and task page details (`data-key`), copy labels, rail and page scroll, and focus (its `id`, or the nearest `data-key` or `id` owner and the position inside it). Entries missing from the update are skipped.
4. A failed poll shows `Connection lost` and the banner and keeps the last page. `Last check` is the client time of the last successful poll.

## Tasks and metrics

The metric definitions, coverage rules and legacy limits are in [Dashboard metrics](../operations.md#dashboard-metrics). Factory Panel blocks follow them:

- Count tasks, not runs. The task distribution and history show one entry per task (`tasks` in `/api/status`, keyed by `cycle_id`). Physical runs are a secondary count: the task page lists them.
- The status filter applies to the task outcome. Retries never add history rows: an archive with 26 early failures and one merged run is one succeeded task with 27 runs.
- Task pages list the runs and steps of a task with status, retry cause, timing, provider, usage and log path. History rows use `task:<cycle_id>` as `data-key` to keep focus; task pages use `page-transitions:`, `page-records:` and `page-run:` keys for expansion state.
- Show coverage next to every usage value, including cache read, cache write and reasoning tokens, and keep `unknown` distinct from a measured zero.
- Label the Ready interval as elapsed Ready wait. CI and review may overlap it, so never call it review time.

## Data behind the dashboard

| Need | Source in `/api/status` | Collected |
| --- | --- | --- |
| Slot cards and rows | `slot_cards[]`: `cycle_id`, `title`, `workflow`, `provider`, `model`, `activity`, `paused_by`, `rail` | yes |
| Waiting PRs | `waiting_prs[]` (`cycle_id`, `pr_url`, `waiting_since`, `rail`) | yes |
| Provider status and pauses | `providers[]` (`status`, `reason_code`, `next_attempt`, `slots`, `cycles`) | yes |
| Paused model group | `providers[].groups` | no |
| Limit windows | `provider_limits[]` | Claude from factory runs and background reads, Codex from background reads, Antigravity from background reads when listed |
| Today and daily trend | `aggregates.by_day` (runs and usage) | yes |
| Task distribution, open and finished tasks | `tasks.counts`, `tasks.*` keyed by `cycle_id` | yes |
| Stage rail and task page | `rail` on cards and tasks; `tasks.*` (`title`, `issue_url`, `branch`, `steps`, `transitions`, `review_rounds`, `attempts[]`) | yes |
| Release distribution and versions | `releases` (`state`, `counts`, `versions`, `unassigned`, `coverage`) | yes |
| Escalated releases and reason | `releases.counts.escalated`, version state and `escalation_reason` | yes; the count is `null` until archive PR holds were checked once |
| Release milestone and pull requests | `releases.versions[].milestone`, `pull_requests` | yes; `null` when not known |
| Breakdown of the last seven days | `aggregates.last_7_days` | yes |
| All-time totals and task usage | `aggregates.usage`, `aggregates.runs`, `tasks.usage`, `attributed`, `unattributed` | yes |
| Model and title for active slots, PR results, cache and reasoning tokens | `active[]`, `tasks.*.prs[]`, every usage object | yes |
| Freshness | `updated_at` (last material data change), `generated_at`. The live page keeps its own last check time. | yes |

[missing-data.md](missing-data.md) specifies every field that the factory does not collect, or collects only in part.
