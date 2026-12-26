# Dashboard design system: Factory Panel

Design reference for the dumb-factory dashboard (`internal/dashboard`). The live page and the offline report both use Factory Panel. The binary embeds the tokens and component classes from `internal/dashboard/factory-panel.css`, which must equal `factory-panel.css` here without the `.demo-bar` rule. A test checks that the two files match. Change both together. Block layout rules, such as the slot grid, history rows, task pages and narrow-screen wrapping, live in `internal/dashboard/dashboard.css` and use only these tokens.

## Contents

| File | What it is |
| --- | --- |
| `factory-panel.css` | Tokens (dark and light themes) and component classes. No dependencies, system fonts only. |
| `components.html` | Static component library, with `factory-panel.css` inlined. Open it from disk: CSS is inlined, no network requests. Every component of the shipped dashboard has a live example and copyable HTML, including the stage rail, waiting PRs, release outcomes and the task page. |
| `sections-and-navigation.md` | Proposal, not shipped: Now, History and Usage sections, a bottom bar on narrow screens and provider limit windows. |

Interactive prototype of the redesign (dark and light, six demo states) and the design canvas: https://claude.ai/artifact/AiNtnaTwCKrDt6puYzMJic. The prototype predates the stage rail, waiting PRs, release outcomes and task pages and is not normative. Where it differs, this README, `components.html` and the rendered templates describe the shipped dashboard.

## Principles

- An instrument panel, not a marketing page. Near-black (or warm white) ground, 1px hairlines, radius 0.
- Monospace for anything a machine wrote: IDs, paths, numbers. System sans for prose.
- Colour only marks state, and every state also has a glyph and a word (`✓ succeeded`, `‖ waiting`).
- A metric always shows its coverage: `$4.87 · measured on 12 of 18 steps`. `unknown` is italic and muted and is never shown as `$0.00`. Empty history says `no data`.
- First screen: header, provider pause, active slots, waiting PRs, summary. Open tasks, history, release outcomes and usage below.
- Read-only: local filters, sorting, usage tabs, expanding rows, task page navigation, the theme switch and copying only.
- Pages fit screens from 360 CSS pixels wide. Wide tables and stage rails scroll inside their own block, never the page.
- No trend charts until telemetry has time series.

## Theme

Without a stored choice the theme follows `prefers-color-scheme`, also when the system theme changes while the page is open. `data-theme="dark"` or `data-theme="light"` on `<html>` forces one. The server-rendered HTML never sets `data-theme`. Only the theme script does.

- The `theme-switch` template renders the `#theme-switch` icon button at the end of the header in both views. The header sits outside `<main>`, so the button stays on task pages and live updates never replace it. It shows a moon in the dark theme and a sun in the light theme. CSS picks the icon with the same selectors as the token blocks. The script keeps `title` and `aria-label` naming the action, e.g. `Switch to light theme`.
- A click forces the other theme and stores `light` or `dark` in `localStorage` under `dumb-factory.theme`. Other stored values are ignored. When storage is unavailable or throws, the switch still works until the page is reloaded.
- `theme.js` runs in its own inline `<script>` at the end of `<head>` and applies the stored choice before the body renders, so the wrong theme never flashes.
- The button is `--target` wide and high, uses the shared focus outline and wraps with the rest of the header on narrow screens.

The token blocks come in a fixed order: `:root,[data-theme="dark"]` (the default), `[data-theme="light"]`, then `@media (prefers-color-scheme:light){:root:not([data-theme="dark"])}` with the same values as the forced light theme. Every colour outside these blocks is a token reference.

## Template integration

- One named template per block in `internal/dashboard/template.html`: `header`, `mode` (badge), `connection` (banner), `snapshot`, `task-pages`, `providers`, `slots`, `waiting`, `summary`, `open-tasks`, `history`, `releases`, `usage` and `footer`. The `blocks` template fixes their order inside `<main>`: provider pauses, slots, waiting PRs and the summary come before history and usage.
- The header and the connection banner sit outside `<main>`. The Live badge, the hidden Connection lost badge and banner, and `data-last-check` exist only in the live page. The offline file shows the Offline snapshot badge.
- Status colour comes from a class, e.g. `class="chip is-{{.Status}}"`. No inline colours and no `template.HTML`.
- Slot cards and waiting PRs render the shared `slot_cards` and `waiting_prs` projections through the `slot`, `waiting-pr` and `rail` templates. Every configured slot gets a card: running (`slot`), paused (`slot is-waiting`) or free (`slot is-free`). Occupied cards and waiting PRs carry `data-cycle`.
- Stage rail: `.rail-scroll` wraps one `<ol class="rail">` that never wraps and scrolls sideways inside the card. Each `li.rail-stage.stage-<state>` has `data-stage`, `data-state`, a glyph and a hidden state word: `✓` done, `●` active, `‖` waiting, `○` pending, `✕` failed, `■` stopped, `–` skipped, `?` unknown. The active stage has `aria-current="step"`. Code and Archive counts read `(N)` and Review rounds `×N`, both only from two. The wrapper's `data-rail` key (`slot:<n>:<cycle_id>` or `waiting:<cycle_id>`) and `data-focus` (active, else last stage) drive the scroll script: both views reveal the focused stage on load, and the live page keeps a rail's manual scroll across a swap unless its key or focus changed.
- Elapsed time on a slot card carries `data-since` (RFC 3339). The live page counts it up. The offline snapshot shows the value at observation.
- Provider pauses: each paused or probing provider gets one `.pause` block inside `.pauses`, with `data-provider`, `data-status`, the bounded `data-reason` code (`quota`, `rate_limit`, `authentication`, `unknown`) and `data-retry-at` (RFC 3339) when the next attempt is known. Its cells show the provider with a status chip (`‖ paused`, `↻ probing`) and the reason, the next retry and the affected slots and cycles, and a `.pause-note` row gives the provider reset and observation times. Only the live page adds the `.big[data-deadline]` countdown that the client ticks. Both views show the absolute `Next attempt at` time, and the offline snapshot runs no timers. Available, recovered and unknown providers follow as `.provider-list` items with chips (`✓ available`, `✓ recovered`, `? unknown`). Without a pause the block says so in words.
- Summary: `.stats` tiles for active slots, tasks (`#task-total`), physical runs (`#run-counts`), release versions (`#release-counts`), cost, input and output tokens and average step duration. A metric tile reads `measured on M of N steps`, adds `partial,` and the `.partial` class when only some steps report, shows `unknown` (`.stat-value.unknown`) when none of the steps report and `no data` (`.stat-value.nodata`) when there are no steps. A measured zero stays a value such as `$0.0000`.
- Task history: `.history-tools` holds the `.seg` status filter (`data-filter` `all`, `succeeded`, `failed`, with `aria-pressed`, All by default) and the `#history-order` status text. `#history-list.history` starts with a `.history-head` row whose Started cell holds `#history-sort[data-sort="started"]`. Each finished task is a `details.task` row with `data-key`, `data-cycle`, `data-group` (`succeeded`, `failed` or `other`, decided in Go), `data-order` (server order, latest effective update first) and `data-start-rank` (1 for the earliest start, 0 when unknown). Its `<summary>` cells show the target and title, a status chip with glyph and reason, runs, PR, start, elapsed time and cost with coverage. The shared `history.js` runs in both views: the filter hides other rows and shows `#history-empty` when none match, and the Started header sorts newest first, then oldest first on the next activation, with unknown starts last. The filter never changes summary totals. Narrow screens hide the column labels except Started and wrap each row.
- Task outcome distribution: `#task-counts.distribution` follows the tiles. It counts tasks, so retries never add entries. The run bar gets one segment per non-zero outcome, sized by `share-1`…`share-20` classes in twentieths, at least one each. The legend lists every outcome with a glyph and an exact count in `data-outcome` and `data-count`, including zeros. `unknown` appears only when present. Without tasks the block shows the `.empty` state instead of a bar.
- Release outcomes: `#release-state` is a `.banner.release-notice` when release data is unavailable (no counts, never zeros) or stale (the failed check and the last complete read), else the observation time. `#release-coverage` lists source coverage. Measured data adds `#release-tiles.stats` with one `.stat` per count (`data-release-count` `versions`, `published`, `failed`, `in_progress`, `unknown`, `attempts` and `data-count`); recovered versions appear under Published as a subset. `#release-list.release-list` starts with a `.release-head` row, and each version is a `details.release` row with `data-key="release:<tag>"`, `data-tag` and `data-state`. Its `<summary>` cells show the tag, a state chip (`✓ published`, `✕ failed`, `● in progress`, `? unresolved`) with `↻ recovered` when it applies, attempts and failed attempts, the publication time and the release link. Expanded rows list publication attempts in a `.table` with outcome chips decided in Go; unknown outcomes and events read `unknown`. Attempts without a version follow in a separate `details.release-unassigned`. Narrow screens hide the column labels and wrap each row.
- Usage: one `#usage` block with a `.seg[role="tablist"]` of Provider, Provider / model and Role tabs (`#usage-tab-<key>`, `data-usage-tab` `provider`, `model`, `role`, with `aria-selected` and `aria-controls`, Provider by default). Every tab renders its `.table-wrap.usage-panel[role="tabpanel"]` (`#usage-panel-<key>`, `data-usage-panel`); panels other than the selected one carry `hidden`. Rows carry `data-usage-key`; an unreported key reads `(unknown)` with the `.unknown` class, and a model row names the unknown part, e.g. `(unknown) / opus`. Steps and cost cells hold a `.bar` with `.bar-fill.fill-0`…`fill-20` (twentieths of the column maximum, at least one for a non-zero value, `fill-0` for zero or unknown) next to the exact value and coverage. Token, cache and reasoning cells show coverage. The shared `usage.js` runs in both views, toggles `hidden`, `aria-selected` and `tabindex`, and supports arrow, Home and End keys, so a saved report switches tabs without requests.
- Task pages: `#task-view` follows the snapshot paragraph and holds the `#task-back` link, one hidden `article.task-page` per retained cycle (`data-task-page="<cycle_id>"`, `data-key="page:<cycle_id>"`, active, waiting and the shown history, deduplicated in Go) and the `#task-missing` notice. Busy slot cards, waiting PRs, open task details and history rows carry a `.task-link` to `#task=<cycle_id>` with `data-task-link` naming its origin (`slot:<n>:<cycle_id>`, `waiting:<cycle_id>`, `task:<cycle_id>`, `history:<cycle_id>`). The shared `task.js` runs in both views: it reads the fragment, shows the matching page, sets `data-view="task"` on `<main>` so the other sections hide, and otherwise shows `#task-missing` with the requested cycle instead of the current slot occupant. Back returns through browser history when a link opened the page and clears the fragment otherwise, then restores the dashboard scroll position and focuses the originating link. A reload keeps the fragment, so the same task stays open.
- Task page content: below the header list each page repeats the cycle's stage rail (`data-rail="page:<cycle_id>"`, revealed when the page opens) and four `.task-block` parts with `data-task-block`. `totals` is a `.stats.task-totals` grid: steps started with finished and active counts at snapshot time (`data-started`, `data-finished`, `data-active`), logical steps (unknown when older runs lack occurrence identity) with executions and runs, code or archive passes with the number of workflow loops, review rounds with change requests, cost and token tiles with coverage and a `data-pending` note for active steps, and worker, host, quota and Ready wait time. `workflow` lists the ordered transitions in a `.table-wrap` table; a requested fix, a conflict repair or another return to a stage before the furthest one reached (Prepare, then Code or Archive, PR, Review and Merge) carries `data-loop` and a `↻ loop` chip, while a retry of the same stage does not. The return to Review after a fix continues that loop and is not counted again. `reviews` holds one `article.review-card` per round (`data-review-round`, `data-outcome`) with an outcome chip that separates `↺ changes requested` from `✕ review failed`, the reviewer, the short head SHA, the verdict, finding totals by severity and affected files, review and fix executions with cost coverage, and the review and fix links. Comment bodies stay on GitHub. `timeline` is an `ol.timeline` of `li.timeline-entry` items (`data-execution`, `data-result`, `data-active` and `.is-active` for the running step) with the stage, attempt, round, a result chip decided in Go, run, worker, start, duration, cost and the local log path. Active steps label duration and cost as pending. Transcript contents are never embedded. Each part shows an `.empty` state without data. Narrow screens stack the totals and review cards in one column, and every list wraps inside its block.

## Verification

Go tests check the rendered markup and claim no visual verification. `internal/dashboard/full_snapshot_test.go` renders the offline report and the live page from one full snapshot: an occupied slot paused by its provider with two review rounds, free slots, a waiting PR, finished tasks with retries and an unmeasured cost, release versions with a recovery and unassigned attempts, three usage tabs and a task page per retained cycle. The tests check that:

- Every block renders with data and no empty state, and both views produce identical slots, waiting PRs, summary, open tasks, history, release outcomes, usage, task pages and footer. Only the live page counts down to a provider retry; both show its absolute time.
- Both pages are self-contained: one inline `<style>`, two inline `<script>` elements (the theme script in `<head>` and the page script), the embedded favicon as the only `<link>`, no external assets, fonts or `url(`, and remote links only to the repository on GitHub. The offline report has no timers or requests. The live page requests only `api/status` and `./`.
- The inline styles equal the embedded assets and contain the three theme selectors in order, the rendered HTML forces no theme, and every state class (`is-*`, `stage-*`, `fill-*`, `share-*`) has a rule.
- Every status chip and rail stage carries a glyph and a word, unknown cost reads `unknown`, and every table and rail sits inside its own scroll container.

The same checks reject deliberately broken pages, such as a remote stylesheet, an offline timer, a forced theme, an unstyled state class or a colour-only chip. Block-specific behaviour has its own tests next to each template. A maintainer checks rendering in both themes, at 360 pixels and on a wide screen, live behaviour and offline use in a browser before the release.

## Live update behaviour (contract unchanged)

1. Poll `GET /api/status` every 5s.
2. When `version` changes, fetch `GET /` and replace only `<main>`, the header title and the `Last data change` value.
3. Before the swap, save scroll position, the focused control (its `id`, or the nearest `data-key` or `id` owner and its position inside it), usage tab, status filter, sort, the selected task page and open tasks and runs (`data-key`). Restore them after. An entry missing from the update is skipped and the rest of the view state stays.
4. A failed poll switches the badge to `Connection lost`, shows the connection banner and keeps the last DOM. `Last check` in the header and the banner is the client time of the last successful poll. The next successful poll restores the Live badge and hides the banner.

## Tasks and metrics

The metric definitions, coverage rules and legacy limits are in [Dashboard metrics](../operations.md#dashboard-metrics). Factory Panel blocks follow them:

- Count tasks, not runs. The summary and history show one entry per task (`tasks` in `/api/status`, keyed by `cycle_id`). Physical runs are a secondary count, and a task shows `N runs` only when it has more than one.
- The status filter applies to the task outcome. Retries never add history rows: an archive with 26 early failures and one merged run is one succeeded task with 27 runs.
- Expanded tasks list their runs and steps with status, retry cause, timing, provider, usage and log path. Use `data-key` for expansion state: `task:<cycle_id>` for tasks and `run:<cycle_id>:<run_id>` for runs.
- Show coverage next to every usage value, including cache read, cache write and reasoning tokens, and keep `unknown` distinct from a measured zero.
- Label the Ready interval as elapsed Ready wait. CI and review may overlap it, so never call it review time.

## Data behind the dashboard

| Need | Source in `/api/status` |
| --- | --- |
| Model for active slots | `active[].steps` and `active[].active_step` (`provider`, `model`) |
| Issue title for active slots | `active[].issue_title` when the run recorded one |
| PR merged state, cost per merged PR | `tasks.*.prs[]` (`status`, `inferred`, `usage`) |
| Attempts per task, cost per successful task | `tasks.*.runs`, `tasks.*.attempts`, `tasks.*.usage` |
| Cache and reasoning tokens | `cache_read_tokens`, `cache_write_tokens` and `reasoning_tokens` in every usage object |
| Per-day aggregates | `aggregates.by_day` (runs and usage) and `tasks.by_day` (task outcomes) |
| Slot cards | `slot_cards[]`: one entry per slot, free or busy, with `cycle_id`, `title`, `workflow`, `provider`, `model`, `activity`, `paused_by` and `rail` |
| Waiting PR block | `waiting_prs[]` (`cycle_id`, `pr_url`, `waiting_since`, `rail`) |
| Stage rail | `rail` on slot cards, waiting PRs and every task: fixed `stages[]` (`key`, `state`, `count`), `active`, `last_stage`, `outcome`, `repair` and `ci` |
| Task page | `tasks.*` keyed by `cycle_id`: `title`, `issue_url`, `branch`, `steps` (started, finished, active, code passes, review rounds, change requests), `transitions`, `review_rounds` and `attempts[].active` |
| Freshness | `updated_at` (last material data change) and `generated_at` (snapshot time). The live page keeps its own last check time in the client. |
| Releases | `releases` (`state`, `counts`, `versions`, `unassigned`, `coverage`) |
| Provider pauses | `providers[]` (`status`, `reason_code`, `next_attempt`, `slots`, `cycles`) |

Deferred: trend charts over the per-day aggregates.
