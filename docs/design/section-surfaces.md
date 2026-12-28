# Section surfaces and slot tiles

Status: implemented for the Now section. Where this page differs from [README.md](README.md), the README describes the shipped dashboard.

Interactive prototype: https://claude.ai/artifact/AiNtnaTwCKrDt6puYzMJic (artboard "dumb-factory dashboard — Now / History / Usage"). It switches between a desktop view and a 390 px mobile view, and between the dark and light themes.

## Why

On the Now section it is hard to see where Active slots ends and Provider limits begins, especially on a phone. Boxing every card in its own border fixed that but made the page look crowded. The rule below separates sections with surfaces and subsections with tint, so the page has fewer outlines.

## Two levels

| Level | What | How it is drawn |
| --- | --- | --- |
| Section | Needs attention, Active slots, Provider limits, Today | 1px border on all sides and its own background. Backgrounds alternate: Active slots and Today on `--band`, Provider limits on `--bg`. Needs attention keeps `--warn-bg` with a `--warn` border. 12 px between sections. |
| Subsection | One slot, one provider or model group | A tile with the `--tile` background, no border. 12 px between tiles. |

Inside a tile nothing else gets a border except status chips.

Today stays as plain metrics without tiles. Four numbers in a row do not need more surfaces.

## Tile states

- **Busy slot**: `--tile`.
- **Waiting slot** and **paused provider group**: `--warn-bg` instead of `--tile`. The status chip still carries the glyph and the word, so colour is not the only signal.
- **Free slot**: no background, a 1px dashed `--line-soft` outline, muted text. An empty slot should look empty.

## Phones

- The Now section has no outer padding. Sections sit 12 px apart on `--gutter`, which is darker than `--bg` in the dark theme and darker than `--band` in the light theme.
- Slot and provider rows become full-width tiles, 8 px apart. Row separators go away.
- History and Usage keep their current padding.

## Pull request link on a slot

- The link sits in the first line of a busy slot, right after the issue link: `#142  PR #59 ↗`. It opens the pull request on GitHub.
- It shows no pull request status. The slot's own status chip already says what the slot is doing.
- The tap area grows to 44 px high with vertical padding and a negative margin, so the line height stays the same.
- Without a pull request the line shows only the issue link.
- This replaces the separate `.row-pr` line under the slot title. The `PR` entry in the desktop details list stays.

## New tokens

| Token | Dark | Light |
| --- | --- | --- |
| `--band` | `#15171B` | `#FFFFFF` |
| `--tile` | `#1D2025` | `#F1F1EE` |
| `--gutter` | `#050607` | `#E6E6E2` |

All three only change backgrounds. Text on them keeps the existing contrast pairs.

## Short limit rows on phones

A limit row keeps the name, the percentages, the meter and one short line: the next reset, the projected limit time of a window ahead of pace, or the next attempt of a paused or probing row. The `stale`, `out of date`, `window ended` and `no data yet` marks stay. Desktop rows keep every fact.

## Deviations of the implementation

- Waiting PRs, which the table above does not list, is a section on `--bg`. Its cards are `--tile` tiles, not `--warn-bg`: they occupy no slot.
- A slot without a pull request shows only the task link. The prototype's `No PR yet · opens after coding` line is not shown.
- When two windows of a row are ahead of pace, the short line shows the 5-hour one. Needs attention names both.
- When a window other than the shown one has ended, the short line also says so.
- The dashed `no data yet` label keeps its outline inside a tile.
