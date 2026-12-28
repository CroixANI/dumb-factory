# Tasks

Each task is one pull request with its tests and documentation. Before each pull request run the AGENTS.md checks: `gofmt -l .`, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

Group 1 is useful on its own and can ship before the page. Tasks 1.1 and 1.4 can run in parallel, and so can 1.2 and 1.5: the first of each pair changes the writer and its files, the second changes the runner, delivery and step fields.

## 1. Recording

- [ ] 1.1 Add `daily.json` with its reader, limit use, agent usage by provider, model and role, and its entry in `docs/operations.md`. Test a fall and a later rise, a reset, a shifted and a missing reset time, an older reading, midnight UTC, a restart, several groups of one provider, `--once` and `resume`, usage of archives and unfinished tasks, more than 90 days, a failed write with its retry, a damaged and a newer file, and a concurrent reader, also on Windows.
- [ ] 1.2 Blocked by 1.1. Add running time and slot time with the reason `unknown` for free slots. Test every state, midnight UTC, a clock change, a long gap, a crash, a stop signal, a quarantined slot, a released pull request, a changed number of slots, a release archive, `--once` and `resume`.
- [ ] 1.3 Blocked by 1.2. Pass the reason for free slots from the scheduler to the writer. Test every reason and their order, a Draft, a blocker in another repository, several blockers, a failed discovery, a failed read of one task, a refused approval, a reason that changes while all slots stay free, and an unchanged number of GitHub calls.
- [ ] 1.4 Record command time in steps for Claude and Codex. Test categories and their order, overlap within and across categories, failed and background commands, subagents, a resumed session, unpaired and oversized events, providers without events and that no command text is stored.
- [ ] 1.5 Blocked by 1.4. Record the change size with its base and head after publication and each push, and the merged head in the merge evidence, also in the later reconciliation. Test path rules for several languages, renames, binary files, conflict repair, a preserved fix pushed by `resume`, a reused slot, a push from outside and a failing Git command.
- [ ] 1.6 Blocked by 1.3 and 1.5. Write `tasks.json` without phases. Test interrupted, resumed, waiting and escalated tasks, a closed pull request, a merge found later, a task that starts before the 90 days and ends within them, old runs, a failed write with its retry, an unsupported version, tasks beyond the dashboard's history, and equality with the usage and rounds on the task page.
- [ ] 1.7 Blocked by 1.6. Store limit pauses as intervals and add the phases to the task records. Test a pause that ends in work, in a stop and in a crash, a failed launch after a pause, failed CI, several waits after Ready, a repeated Ready on one head, a restart during the wait, a merged head that was not observed, a merge found after downtime, old runs and that the phases add up to the delivery time.

## 2. Statistics

- [ ] 2.1 Blocked by 1.7. Read both files in `internal/fleet` apart from the overview and add `internal/stats` with periods, figures, coverage and comparisons. Test an oversized, damaged and briefly unreadable file while the overview keeps updating, period borders, medians, unknown cost, a zero in the earlier period, the start of recording of each figure in an upgraded repository, both totals, limit use of several repositories, tasks without review, retried and resumed rounds, unknown verdicts, and repositories without data. Add a boundary test that forbids I/O, HTTP and HTML imports in `internal/stats`.
- [ ] 2.2 Blocked by 2.1. Add the Statistics page and its link in the overview. Test both periods, one repository, escaping, refresh, response headers, empty data, both themes, a self-contained page, and links to tasks inside and outside the dashboard's history for live and stopped factories. If `cloud-publishing` has shipped, test that its output contains no statistics, link or signal count. Otherwise that change adds the test.
- [ ] 2.3 Blocked by 2.2. Add signals with their documented thresholds and the number in the overview link. Test each threshold on both sides, each minimum sample, two repositories with 12 hours each, a stale limit reading, the period and repositories of the number in the overview, and that `Needs attention` stays unchanged.

## 3. Integration

- [ ] 3.1 Blocked by 2.3. Add an end-to-end test with two factories and one hub from delivery to the page. Describe every figure, threshold and limitation in `docs/statistics.md`, including one account per provider, link it from `docs/hub.md`, update `docs/architecture.md` and check that all five release targets build.
- [ ] 3.2 Blocked by 3.1. Maintainer acceptance, not for an agent: compare the page with the repository dashboards on real data, check a phone, and review the thresholds after two weeks.
