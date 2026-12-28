# Tasks

Each task is one pull request with its tests and documentation. Before each pull request run the AGENTS.md checks: `gofmt -l .`, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

Group 1 is useful on its own and can ship before the page.

## 1. Recording

- [ ] 1.1 Add `limit-history.jsonl` with its reader, retention and entry in `docs/operations.md`. Test unchanged, older and hourly readings, a reset, several groups of one provider, a damaged line, a write failure and removal after 90 days.
- [ ] 1.2 Blocked by 1.1. Add `slot-history.jsonl` with working, waiting, paused and free slots and the reason `unknown` for free slots. Test a crash, an orderly stop, draining, a released pull request, a changed number of slots, `--once` and `resume`.
- [ ] 1.3 Blocked by 1.2. Pass the reason for free slots from the scheduler to the history. Test every reason, their order, a failed discovery and an unchanged number of GitHub calls.
- [ ] 1.4 Record command time in steps for Claude and Codex. Test categories, overlapping, failed, unfinished and background commands, subagents, a resumed session, providers without events and that no command text is stored.
- [ ] 1.5 Blocked by 1.4. Record the change size after publication and each push. Test path rules for several languages, renames, binary files, conflict repair, `resume` and a failing Git command.
- [ ] 1.6 Blocked by 1.3 and 1.5. Write `tasks.json` with phases that do not overlap. Test interrupted and resumed tasks, a merge found later, missing CI results, limit pauses, conflict repair, old runs, an unsupported version and equality with the usage on the task page.

## 2. Statistics

- [ ] 2.1 Blocked by 1.6. Read the new files in `internal/fleet` and add `internal/stats` with periods, indicators, coverage and comparisons. Test period borders, medians, small samples, unknown cost, merged limit readings, resets, slot time and repositories without data. Add a boundary test that forbids I/O, HTTP and HTML imports in `internal/stats`.
- [ ] 2.2 Blocked by 2.1. Add the Statistics page and its link in the overview. Test both periods, one repository, escaping, refresh, response headers, empty data, both themes and a self-contained page.
- [ ] 2.3 Blocked by 2.2. Add signals with their documented thresholds and the number in the overview link. Test each threshold on both sides, the minimum samples and that `Needs attention` stays unchanged.

## 3. Integration

- [ ] 3.1 Blocked by 2.3. Add an end-to-end test with two factories and one hub from delivery to the page. Describe every indicator, threshold and limitation in `docs/statistics.md`, link it from `docs/hub.md`, update `docs/architecture.md` and check that all five release targets build.
- [ ] 3.2 Blocked by 3.1. Maintainer acceptance, not for an agent: compare the page with the repository dashboards on real data, check a phone, and review the thresholds after two weeks.
