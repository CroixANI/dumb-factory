# Tasks

Deliver this change in two pull requests. Pull request 2 is blocked by pull request 1. Archive it only after `group-dashboard-attempts`, which introduces most of the requirements modified here. Collecting the missing data is not part of these two pull requests. Release milestones, pull requests, escalations and the seven-day breakdown follow in later ones (sections 7 to 9); `docs/design/missing-data.md` describes the rest.

Each task includes unit tests. Before each pull request run the AGENTS.md checks with golangci-lint 2.16.0 and `.golangci.yml`: `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. Data contract (pull request 1)

- [x] 1.1 Add provider limit windows to the snapshot and the status API with a pace projection computed from the observation time. Test the projection, invalid percentages, missing resets, expired windows, exact JSON and copies.
- [x] 1.2 Add optional paused model groups to provider availability, live pauses, the status API and `state.json`. Test copies and state files without groups.
- [x] 1.3 Add release milestones, pull requests, escalations and the seven-day usage window. Test exact JSON with and without data and that uncollected values stay `null` or empty.
- [x] 1.4 Blocked by 1.1, 1.2 and 1.3. Write `docs/design/missing-data.md` for the change that collects this data and link it from the design README and the operations guide.

## 2. Sections and navigation (pull request 1)

- [x] 2.1 Split the document into Now, History and Usage with one navigation element and fragment addresses. Test the default section, unknown views, the older release address, task pages from each section and both views.
- [x] 2.2 Blocked by 2.1. Turn the navigation into a fixed bottom bar on narrow screens. Test target size, safe-area padding, the selected item and that content is not covered.
- [x] 2.3 Blocked by 2.1. Keep the open section, focus and scroll position across live updates. Test an update in each section and return from a task page.

## 3. Now (pull request 1)

- [x] 3.1 Blocked by 1.1, 1.2 and 2.1. Replace the provider pause block with provider limits. Test every fact of the former pause block, model groups, missing data, expired windows and both views.
- [x] 3.2 Blocked by 3.1. Add needs attention for waiting slots and windows ahead of pace. Test that it is absent without a reason and ignores missing and expired data.
- [x] 3.3 Blocked by 2.1. Show compact slot rows on narrow screens and waiting PRs below the slots. Test waiting, running and free slots.
- [x] 3.4 Blocked by 2.1. Add the Today summary for the current UTC day. Test coverage, unknown cost, a day without work and the UTC boundary.

## 4. History (pull request 2)

- [x] 4.1 Blocked by 2.1. Add task and release outcome distributions above the Tasks and Release outcomes tabs. Test zero counts, unresolved releases, unavailable release data and the uncollected escalated count.
- [x] 4.2 Blocked by 4.1. Move open tasks above the finished tasks and restyle the task rows for narrow screens. Add the Other choice to the status filter for escalated, interrupted and unknown outcomes. Test every filter choice, sorting, pages, expansion and addresses.
- [x] 4.3 Blocked by 1.3 and 4.1. Show milestone, pull requests, time from first merge and escalation reason on release versions. Test missing, empty and complete data.

## 5. Usage (pull request 2)

- [x] 5.1 Blocked by 2.1. Add the seven-day trend with a cost and token switch. Test days without work, partial coverage, unknown values, the UTC boundary and the offline report.
- [x] 5.2 Blocked by 1.3 and 5.1. Move the breakdown, all-time totals and the task usage table to Usage and name the period of each. Test all-time data, seven-day data and tab state.

## 6. Documentation and verification

- [x] 6.1 Record requirements, decisions and the archive order in this OpenSpec change.
- [x] 6.2 Blocked by 4.3 and 5.2. Update the design README, the component library, the sections design, the operations guide and the project README to match the shipped dashboard (pull request 2).
- [x] 6.3 Blocked by 4.3 and 5.2. Extend the full-snapshot tests to every section with collected and uncollected data in both views (pull request 2).
- [x] 6.4 Blocked by 6.2 and 6.3. Maintainer acceptance, not for an agent: check both views in both themes at 360 pixels and on a wide screen, including the bottom bar, live updates, a lost connection and an offline report.
- [x] 6.5 Blocked by 6.4 and the archive of `group-dashboard-attempts`. Archive this change and check that every modified requirement matches the archived text it replaces.

## 7. Release milestones and pull requests (later pull request)

- [x] 7.1 Collect milestones and their merged pull requests in the background collector and keep them in `releases.json`. Test matching by title, two matches, an empty milestone, failed and partial reads, the limit per refresh, an unchanged and a changed milestone, and files without the new fields.
- [x] 7.2 Blocked by 7.1. Update the operations guide, the design documents and this change.

## 8. Release escalations (later pull request)

- [x] 8.1 Collect archive pull request holds in the background collector, record stalls from the lifecycle reconciler and keep both in `releases.json`. Test holds, the failure limit, every end condition, a failed read, the unknown and zero count, restarts and files without the new fields.
- [x] 8.2 Blocked by 8.1. Update the operations guide, the design documents and this change.

## 9. Usage of the last seven days (later pull request)

- [x] 9.1 Compute the breakdown by provider, model and role of the last seven UTC days from the recorded runs and move it on a new day. Test the window bounds, the totals against `by_day`, coverage, deduplication, a week without work, midnight, a missing time and the rendered page.
- [x] 9.2 Blocked by 9.1. Update the operations guide, the design documents and this change.
