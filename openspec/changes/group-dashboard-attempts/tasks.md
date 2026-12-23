# Tasks

Start after the 0.0.9 Ready handoff. Complete sections 1–5 before the redesign without an intermediate release. Deliver section 6 with Factory Panel in 0.0.10. Each task includes unit tests and the AGENTS.md checks with golangci-lint 2.16.0 and .golangci.yml. Run `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. Identity and recovery

- [ ] 1.1 Extend versioned summaries and snapshot cloning with cycle, milestone, occurrence, execution and ordering fields. Test legacy reads and immutable copies.
- [ ] 1.2 Blocked by 1.1. Assign and restore cycle and occurrence identities in issue and archive tracing. Test restart, resume, Ready handoff, reopening, changed archive sets and review rounds.
- [ ] 1.3 Blocked by 1.2. Reduce outcomes and grouped history in the writer before limits. Test legacy inference, missing targets, duplicate updates, repeated successes, stale failures and UTC boundaries.

## 2. Measurements

- [ ] 2.1 Blocked by 1.2. Record retry causes and delivery milestones with PR identity. Test early failures, changed heads, quota pauses and repair intervals.
- [ ] 2.2 Blocked by 1.1. Normalize available cache and reasoning counters from supported adapters. Test ACP, unknown values, included subsets, cumulative resets and duplicate reports.
- [ ] 2.3 Blocked by 1.3, 2.1 and 2.2. Aggregate durations and usage by task and PR. Reconcile attributed and unattributed spend with existing totals across partial coverage and host waits.

## 3. Dashboard contract

- [ ] 3.1 Blocked by 2.3. Add safe grouped status API fields alongside existing run fields. Test privacy, waiting work and snapshot consistency.
- [ ] 3.2 Blocked by 3.1. Render task cards and expandable rows with attempt counts and measurement details. Test offline and live parity, expansion on refresh and 51 retries alongside 49 other tasks.
- [ ] 3.3 Blocked by 3.2. Document metric definitions, legacy limits and coverage. Verify a synthetic archive with 26 early failures and one success in both reports and update Factory Panel guidance.

## 4. GitHub release outcomes

- [ ] 4.1 Blocked by 1.1. Collect and cache read-only release and publication attempt metadata. Test pagination, missing permissions, retention gaps and refresh throttling with fake gh responses.
- [ ] 4.2 Blocked by 4.1. Reconcile tagged outcomes and recovered versions. Test milestone and tag triggers, ambiguous commits, reruns, drafts, cancelled jobs and failures after publication.
- [ ] 4.3 Blocked by 4.2 and 3.2. Add release counts and expandable attempt details to the status API and both reports. Document coverage and test stale snapshots, unavailable data and unchanged task totals.

## 5. Data for detailed slots and tasks

- [ ] 5.1 Blocked by 1.2. Publish active execution metadata and reconcile final metrics. Test interrupted starts, model changes, pending values and resume in another slot.
- [ ] 5.2 Blocked by 2.1 and 5.1. Preserve ordered workflow transitions, confirmed Ready and available CI observations by head. Test missing evidence, disabled review and conflict repair.
- [ ] 5.3 Blocked by 5.2. Project safe per-round review summaries and fix links. Test retry versus round counts, changed heads, severity and file totals, link availability and redaction.
- [ ] 5.4 Blocked by 3.1. Expose pause reasons, affected cycles, provider availability and last material update. Test unchanged polls, unknown providers and offline timestamps.
- [ ] 5.5 Blocked by 3.1, 5.3 and 5.4. Build shared task and fixed stage projections in Go. Test issue, archive, resume, partial legacy data and waiting work.

## 6. Factory Panel integration in 0.0.10

- [ ] 6.1 Blocked by 3.3, 4.3 and 5.5. Connect detailed slot cards, stage rails, provider banner and task outcome distribution to the shared projection. Test single-line rails on narrow cards, initial coding, Code (2) during a fix, Review ×2, retry deduplication and inline Merge. Verify empty, disconnected and quota-paused states.
- [ ] 6.2 Blocked by 6.1. Add cycle navigation from slots, waiting PRs and history. Test slot reuse, missing cycles, back navigation and refresh with a selected task.
- [ ] 6.3 Blocked by 6.2. Render task totals, workflow loops, review cards and execution timeline in both views. Verify coverage, privacy, narrow layouts, both themes and offline navigation.
