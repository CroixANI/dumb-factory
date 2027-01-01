# Section surfaces and slot tiles

Status: implemented for the Now section and the task page. Where this page differs from [README.md](README.md), the README describes the shipped dashboard.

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
- History and Usage keep their current padding. On History the title and the tabs share a row below the distribution cards.

## Pull request link on a slot

- The link sits in the first line of a busy slot, right after the issue link: `#142  PR #59 ↗`. It opens the pull request on GitHub.
- It shows no pull request status. The slot's own status chip already says what the slot is doing.
- The tap area grows to 44 px high with vertical padding and a negative margin, so the line height stays the same.
- Without a pull request the line shows only the issue link. While the task is still being prepared or coded, the line `No PR yet · opens after coding` follows the title. On the PR stage the line reads `No PR yet · checking and publishing`.
- This is the only pull request link of the card, on desktop and on phones.

## Task page

The task page uses the same two levels: four bordered sections, 12 px apart, on `--band`, `--bg`, `--band` and `--bg`, with 20 px padding (16px 14px on phones). Review rounds and executions are `--tile` tiles. Totals stay plain metrics, like Today. Tables, identifiers and runs sit in two closed blocks at the end of the timeline. Phones do not use `--gutter` here, and the page keeps its usual padding. The [README](README.md#task-pages) describes the content.

## New tokens

| Token | Dark | Light |
| --- | --- | --- |
| `--band` | `#15171B` | `#FFFFFF` |
| `--tile` | `#1D2025` | `#F1F1EE` |
| `--gutter` | `#050607` | `#E6E6E2` |

All three only change backgrounds. Text on them keeps the existing contrast pairs.

## Short limit rows on phones

A limit row keeps the name, the percentages, the meter and one short line: the next reset, the projected limit time of a window ahead of pace, or the next attempt of a paused or probing row. The `stale`, `out of date`, `window ended` and `no data yet` marks stay. Desktop rows show both resets on one line, with the projected limit time of a window ahead of pace after its reset. The observation time is in the tooltip. Only a paused or probing row shows its status and the facts of the pause. The overview of all factories uses the same short row on phones.

## Deviations of the implementation

- Waiting PRs, which the table above does not list, is a section on `--bg`. Merge-wait cards are `--tile` tiles, not `--warn-bg`: they occupy no slot. Cards of PRs that need the owner come first, on `--warn-bg` with a `--warn` left border. A slot card with such a PR has the same border. On phones a card with a name instead of an issue number keeps its chip on the first line and moves the pull request link below the name.
- Desktop cards keep the stage rail, which the prototype does not have, and show the name of a review fix or conflict repair. Phones hide both.
- The `No PR yet` line appears only for an issue task that has no pull request, on the Prepare, Code and PR stages. It does not appear for an archive or a repair.
- Work without a slot, such as a release archive, has a card on `--tile` labelled `Release archive · outside slots`, and the count adds `+ 1 outside slots`. The prototype does not cover it.
- A paused or probing limit row keeps its status chip, reason, next attempt and the other facts of the pause on desktop.
- When two windows of a row are ahead of pace, the short line shows the 5-hour one. Needs attention names both.
- When a window other than the shown one has ended, the short line also says so.
- The time bar of a task page adds a `--warn` segment for quota pauses and a `--muted` one for steps outside code and review.
- The dashed `no data yet` label keeps its outline inside a tile.
