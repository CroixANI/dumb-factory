# Dashboard design system: Factory Panel

Design reference for the dumb-factory dashboard (`internal/dashboard`). This folder is documentation only: nothing here is embedded in the binary yet.

## Contents

| File | What it is |
| --- | --- |
| `factory-panel.css` | Tokens (dark and light themes) and component classes. No dependencies, system fonts only. |
| `components.html` | Static component library. Open it from disk: CSS is inlined, no network requests. Every component has a live example and copyable HTML. |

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

- One named template per block: header, provider pause, slots, summary, history, usage, footer.
- Status colour comes from a class, e.g. `class="chip is-{{.Status}}"`. No inline colours and no `template.HTML`.
- The provider pause block carries `data-retry-at` (RFC 3339). In Live, the client ticks the countdown. The offline snapshot shows the absolute time and runs no timers.

## Live update behaviour (contract unchanged)

1. Poll `GET /api/status` every 5s.
2. When `version` changes, fetch `GET /` and replace only `<main>`.
3. Before the swap, save scroll position, focused element id, usage tab, status filter, sort, and open run ids (`data-run-id`). Restore them after.
4. A failed poll switches the badge to `Connection lost` and keeps the last DOM. `Last good check` is the client time of the last successful poll.

## Proposed future fields (not required by the design)

- `data_changed_at` separate from `checked_at` in `/api/status`
- Issue title and model for active slots
- Pause reason code (`quota`, `rate_limit`, `auth`)
- PR merged state, to show cost per merged PR
- Attempts per issue, to show cost per successful task
- Cache-read tokens
- Per-day aggregates, which would allow trend charts
