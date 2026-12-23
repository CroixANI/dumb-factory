# Tasks

Start after the 0.0.9 Ready handoff. Complete before the 0.0.10 redesign. Each task includes unit tests and the AGENTS.md checks with golangci-lint 2.16.0 and .golangci.yml. Run `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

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
