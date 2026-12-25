# Dashboard design system: Factory Panel

Design reference for the dumb-factory dashboard (`internal/dashboard`). The binary embeds the tokens and component classes from `internal/dashboard/factory-panel.css`, which must equal `factory-panel.css` here without the `.demo-bar` rule. A test checks that the two files match. Change both together. Styles for blocks that are not restyled yet live in `internal/dashboard/dashboard.css` and use only these tokens.

## Contents

| File | What it is |
| --- | --- |
| `factory-panel.css` | Tokens (dark and light themes) and component classes. No dependencies, system fonts only. |
| `components.html` | Static component library, with `factory-panel.css` inlined. Open it from disk: CSS is inlined, no network requests. Every component has a live example and copyable HTML. |

Interactive prototype of the redesigned dashboard (dark and light, six demo states) and the design canvas: https://claude.ai/artifact/AiNtnaTwCKrDt6puYzMJic

## Principles

- An instrument panel, not a marketing page. Near-black (or warm white) ground, 1px hairlines, radius 0.
- Monospace for anything a machine wrote: IDs, paths, numbers. System sans for prose.
- Colour only marks state, and every state also has a glyph and a word (`✓ succeeded`, `‖ waiting`).
- A metric always shows its coverage: `$4.87 · measured on 12 of 18 steps`. `unknown` is italic and muted and is never shown as `$0.00`. Empty history says `no data`.
- First screen: header, provider pause, active slots, summary. History and usage below.
- Read-only: local filters, sorting, expanding rows and copying only.
- No trend charts until telemetry has time series.

## Theme

The theme follows `prefers-color-scheme`. Set `data-theme="dark"` or `data-theme="light"` on `<html>` to force one.

## Template integration

- One named template per block in `internal/dashboard/template.html`: `header`, `mode` (badge), `connection` (banner), `snapshot`, `providers`, `slots`, `waiting`, `summary`, `open-tasks`, `history`, `releases`, `usage` and `footer`. The `blocks` template fixes their order inside `<main>`: provider pauses, slots, waiting PRs and the summary come before history and usage.
- The header and the connection banner sit outside `<main>`. The Live badge, the hidden Connection lost badge and banner, and `data-last-check` exist only in the live page. The offline file shows the Offline snapshot badge.
- Status colour comes from a class, e.g. `class="chip is-{{.Status}}"`. No inline colours and no `template.HTML`.
- Slot cards and waiting PRs render the shared `slot_cards` and `waiting_prs` projections through the `slot`, `waiting-pr` and `rail` templates. Every configured slot gets a card: running (`slot`), paused (`slot is-waiting`) or free (`slot is-free`). Occupied cards and waiting PRs carry `data-cycle`.
- Stage rail: `.rail-scroll` wraps one `<ol class="rail">` that never wraps and scrolls sideways inside the card. Each `li.rail-stage.stage-<state>` has `data-stage`, `data-state`, a glyph and a hidden state word: `✓` done, `●` active, `‖` waiting, `○` pending, `✕` failed, `■` stopped, `–` skipped, `?` unknown. The active stage has `aria-current="step"`. Code and Archive counts read `(N)` and Review rounds `×N`, both only from two. The wrapper's `data-rail` key (`slot:<n>:<cycle_id>` or `waiting:<cycle_id>`) and `data-focus` (active, else last stage) drive the scroll script: both views reveal the focused stage on load, and the live page keeps a rail's manual scroll across a swap unless its key or focus changed.
- Elapsed time on a slot card carries `data-since` (RFC 3339). The live page counts it up. The offline snapshot shows the value at observation.
- The provider pause block carries `data-retry-at` (RFC 3339). In Live, the client ticks the countdown. The offline snapshot shows the absolute time and runs no timers.

## Live update behaviour (contract unchanged)

1. Poll `GET /api/status` every 5s.
2. When `version` changes, fetch `GET /` and replace only `<main>`, the header title and the `Last data change` value.
3. Before the swap, save scroll position, focused element id, usage tab, status filter, sort, and open run ids (`data-run-id`). Restore them after.
4. A failed poll switches the badge to `Connection lost`, shows the connection banner and keeps the last DOM. `Last check` in the header and the banner is the client time of the last successful poll. The next successful poll restores the Live badge and hides the banner.

## Tasks and metrics

The metric definitions, coverage rules and legacy limits are in [Dashboard metrics](../operations.md#dashboard-metrics). Factory Panel blocks follow them:

- Count tasks, not runs. The summary and history show one entry per task (`tasks` in `/api/status`, keyed by `cycle_id`). Physical runs are a secondary count, and a task shows `N runs` only when it has more than one.
- The status filter applies to the task outcome. Retries never add history rows: an archive with 26 early failures and one merged run is one succeeded task with 27 runs.
- Expanded tasks list their runs and steps with status, retry cause, timing, provider, usage and log path. Use `data-key` for expansion state: `task:<cycle_id>` for tasks and `run:<cycle_id>:<run_id>` for runs.
- Show coverage next to every usage value, including cache read, cache write and reasoning tokens, and keep `unknown` distinct from a measured zero.
- Label the Ready interval as elapsed Ready wait. CI and review may overlap it, so never call it review time.

## Data available to the redesign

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

Still proposed, not required by the design:

- `data_changed_at` separate from `checked_at` in `/api/status`
- Pause reason code (`quota`, `rate_limit`, `auth`)
- Trend charts over the per-day aggregates
