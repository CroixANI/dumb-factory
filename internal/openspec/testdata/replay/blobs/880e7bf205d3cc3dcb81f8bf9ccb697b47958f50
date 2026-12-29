# Proposal

## Why

The dashboard puts slots, provider pauses, summary tiles, open tasks and usage on one long page. On a phone the state a developer checks most often competes with tables they rarely read. The design in `docs/design/sections-and-navigation.md` splits the page into Now, History and Usage, and adds provider limits that the factory does not collect yet. The page needs a stable data format for them before collection is built.

## What Changes

- Split the single document into three client-side sections, Now (default), History and Usage, with one navigation element that becomes a fixed bottom bar on narrow screens. Task pages open from any section.
- **Now** shows a needs-attention block when something waits or runs ahead of its limit, active slots, waiting PRs, provider limits and the current UTC day. Provider limits replace the separate provider pause block and keep all of its facts.
- **History** shows task and release outcome distributions above two tabs, Tasks and Release outcomes. Open tasks move above the finished tasks. The old `#view=releases` address keeps working.
- **Usage** shows a seven-day trend for cost or tokens, the provider, model and role breakdown, and the all-time totals.
- Define the data format for values the factory does not collect yet: provider limit windows, paused model groups, release milestones, pull requests and escalations, and usage of the last seven days. `/api/status` reports them as `null`, absent or an empty list.
- Draw uncollected values as zeros with a visible `no data yet` label. This is an exception for these new fields only. Metrics the factory measures keep telling `unknown` from a measured zero.

Collecting the missing data is not part of the two pull requests that deliver this change. Later pull requests collect release milestones with their merged pull requests, and escalated releases, with read-only GitHub calls in the existing background collector. Another computes the seven-day breakdown from the recorded runs, without new calls or records. `docs/design/missing-data.md` hands off the rest.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `progress-dashboard` replaces the main page with separate history and release pages by three sections, adds needs attention, provider limits, the Today summary and the usage trend, and defines the contract for uncollected data.

## Impact

The store snapshot, `state.json` and the status API gain optional fields. Existing fields, record formats and addresses stay valid. The dashboard templates, scripts and styles change. Scheduling, quota handling, release publication and stored run records do not. The later release collection adds read-only GitHub calls and keeps milestones and escalations in `releases.json`.

Several modified requirements exist only in the unarchived change `group-dashboard-attempts`, including the theme-switch wording that pull request #482 adds to it. Archive this change after `group-dashboard-attempts`. The modified requirements here carry their full text, with the wording of #482.
