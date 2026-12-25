# Tasks

Build on the Ready handoff released in 0.0.9. Complete sections 1–5 before the redesign without an intermediate release. Deliver sections 6 and 7 with Factory Panel in 0.0.10. Create all Tasks in sections 1–7 and the tasks of `milestone-retry-backoff` in the same release/0.0.10 milestone before dispatch or the first closure. Name both `openspec/changes/group-dashboard-attempts` and `openspec/changes/milestone-retry-backoff` in the milestone description. Create task 7.4 without `agent:ready`, because the maintainer performs it. Confirm the full inventory before enabling work. Archive and close only after both phases finish.

When creating GitHub issues, resolve each listed prerequisite to its real issue number. Write one standalone `Blocked by #NNN` line per dependency. Verify the parsed set against this plan, including cross-release links. Never combine numbers on one line.

Each task includes unit tests and the AGENTS.md checks with golangci-lint 2.16.0 and .golangci.yml. Run `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. Identity and recovery

- [x] 1.1 Blocked by release-slots-for-ready-prs task 3.4 (0.0.9 integration). Extend schema v1 summaries and snapshot cloning with cycle, milestone, occurrence, execution and ordering fields. Test legacy reads, older reader compatibility and immutable copies.
- [x] 1.2 Blocked by 1.1. Assign and restore cycle and occurrence identities in issue and archive tracing. Test restart, resume, Ready handoff, reopening, empty and changed archive sets, PR reuse, remaining work after merge, distinct legacy PRs sharing a branch, repair linkage and review rounds.
- [x] 1.3 Blocked by 1.2. Emit typed merge and revalidated no-work evidence from delivery and release reconciliation. Reduce cycle outcomes and grouped history in the writer before limits. Test verified merges, revalidated no-work archives, intermediate resume and repair success, legacy inference, missing targets, duplicate updates, repeated successes, stale failures and UTC boundaries.
- [ ] 1.4 Blocked by 1.3. Reconcile unresolved issue and archive PRs at startup and on throttled refresh through the writer. Test offline merge versus no-work, closure without merge, stale responses, repeated reads and GitHub failures.

## 2. Measurements

- [x] 2.1 Blocked by 1.2. Record retry causes and delivery milestones with PR identity. Test early failures, changed heads, quota pauses and repair intervals.
- [ ] 2.4 Blocked by 2.1 and 1.4. Configure and document an optional human-only login allowlist. Collect submitted review times through cached, rate-limited pagination. Test the empty default, shared logins, head changes, partial pages and backoff.
- [x] 2.2 Blocked by 1.1. Normalize available cache and reasoning counters from supported adapters. Test ACP, unknown values, included subsets, cumulative resets and duplicate reports.
- [ ] 2.3 Blocked by 1.4, 2.1, 2.2 and 2.4. Aggregate durations and usage by task and PR. Reconcile attributed and unattributed spend with existing totals across partial coverage and host waits.

## 3. Dashboard contract

- [ ] 3.1 Blocked by 2.3. Add safe grouped status API fields alongside existing run fields. Test privacy, waiting work and snapshot consistency.
- [ ] 3.2 Blocked by 3.1. Render task cards and expandable rows with attempt counts and measurement details. Test offline and live parity, expansion on refresh and 51 retries alongside 49 other tasks.
- [ ] 3.3 Blocked by 3.2. Document metric definitions, legacy limits and coverage. Verify a synthetic archive with 26 early failures and one success in both reports and update Factory Panel guidance.

## 4. GitHub release outcomes

- [x] 4.1 Blocked by 1.1. Collect and cache read-only release and publication attempt metadata. Test pagination, missing permissions, retention gaps and refresh throttling with fake gh responses.
- [ ] 4.4 Blocked by 1.1. Implement the release-publication delta by adding a structured run-name to release.yml for milestone and tag events. Test names for early failures and preserve existing triggers and publication checks.
- [ ] 4.2 Blocked by 4.1 and 4.4. Reconcile tagged outcomes and recovered versions. Test realistic gh fixtures for generic legacy titles, structured milestone and tag triggers, ambiguous commits, reruns, drafts, cancelled jobs and failures after publication.
- [ ] 4.3 Blocked by 4.2 and 3.2. Add release counts and expandable attempt details to the status API and both reports. Document coverage and test stale snapshots, unavailable data and unchanged task totals.

## 5. Data for detailed slots and tasks

- [ ] 5.1 Blocked by 2.3. Publish active execution metadata and reconcile final metrics. Test interrupted starts, model changes, pending values and resume in another slot.
- [ ] 5.2 Blocked by 2.1 and 5.1. Preserve ordered workflow transitions, confirmed Ready and available CI observations by head. Test missing evidence, disabled review and post-Ready conflict repair followed by fresh approval.
- [ ] 5.3 Blocked by 5.2. Project safe per-round review summaries and fix links. Test retry versus round counts, changed heads, severity and file totals, link availability and redaction.
- [ ] 5.4 Blocked by 3.1. Expose pause reasons, affected cycles, provider availability and last material update. Test unchanged polls, unknown providers and offline timestamps.
- [ ] 5.5 Blocked by 3.1, 5.3 and 5.4. Build shared task and fixed stage projections in Go. Test issue, archive, resume, partial legacy data and waiting work.

## 6. Factory Panel foundation in 0.0.10

- [ ] 6.1 Blocked by 3.3, 4.3 and 5.5. Move Factory Panel tokens and component classes into embedded assets and rebuild the page shell with one template per block: header, mode badge, connection banner, block order and footer. Test both themes, forced themes, offline self-containment and escaping.
- [ ] 6.2 Blocked by 6.1. Connect detailed slot cards, stage rails and the waiting PR block to the shared projection. Test free slots, active-stage visibility and scroll retention on narrow single-line rails, issue and archive conflict repair counters and resets, initial coding, Code (2) during a fix, Review ×2 and inline Merge.
- [ ] 6.3 Blocked by 6.2. Restyle the provider pause notice, task outcome summary and distribution. Test retry deduplication, coverage labels, unknown versus zero and the empty, disconnected and quota-paused states.
- [ ] 6.4 Blocked by 6.3. Restyle grouped history and add the status filter and start time sorting with expansion. Preserve focus, scroll, filter, sorting and expansion across live updates. Test entries that disappear and the offline report.
- [ ] 6.5 Blocked by 6.4. Add the Provider, Provider / model and Role usage tabs and restyle release outcomes. Preserve the selected tab across live updates. Test unknown values, coverage labels and the offline report.

## 7. Task pages and verification in 0.0.10

- [ ] 7.1 Blocked by 6.5. Add cycle navigation from slots, waiting PRs and history. Test slot reuse, missing cycles, back navigation and refresh with a selected task.
- [ ] 7.2 Blocked by 7.1. Render task totals, workflow loops, review cards and execution timeline in both views. Test coverage, privacy, narrow layout rules, theme selectors and offline navigation.
- [ ] 7.3 Blocked by 7.2. Add tests that render both views from one full snapshot and check every block, self-containment and theme selectors. Update the design README, operations and the project README to match the shipped dashboard.
- [ ] 7.4 Blocked by 7.3. Maintainer acceptance, not for an agent: in a browser, check both views in light and dark themes at 360 pixels and on a wide screen, with and without network access. Exercise every scenario of the Factory Panel presentation, readable states, history and usage controls, view state, detailed slots and task page requirements, including the status filter, sorting, usage tabs, task page and back navigation, a missing cycle, narrow rail reveal, the live countdown, a lost connection and view state across live updates. A scenario that cannot be produced on demand counts as covered by its Go tests; record which ones in the issue. File defects in the milestone before closing this issue.
