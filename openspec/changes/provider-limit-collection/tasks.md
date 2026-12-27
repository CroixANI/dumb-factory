# Tasks

Each numbered group is one pull request with its tests and documentation. Before each pull request run the AGENTS.md checks: `gofmt -l .`, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

Groups 1 and 2 can run in parallel. Group 3 is blocked by group 1. Groups 4 and 5 are blocked by group 3 and can run in parallel. Group 6 is blocked by groups 1 to 5.

## 1. Claude limits from factory runs

- [x] 1.1 Add `RecordLimits`, `limits.json` and the published list to the telemetry writer. Verify with tests for replacement, an older reading, unchanged values, copies, a restart, and missing, damaged and newer files.
- [x] 1.2 Blocked by 1.1. Report `unifiedWindows` from the Claude stream through the coder and reviewer to the writer. Verify with a sanitized fixture and tests for one missing window, an unknown structure, unchanged quota detection, `--once` and the rendered page without `no data yet`.
- [x] 1.3 Blocked by 1.2. Update `docs/operations.md`, `docs/architecture.md` and item 1 of `docs/design/missing-data.md`. Verify that no text still says that limits are never collected.

## 2. Stale readings on the page

- [x] 2.1 Mark readings older than the limit as stale and exclude them from pace, projection and needs attention. Verify in both views with tests just below and above the limit, for a paused row and for a passed reset.
- [x] 2.2 Blocked by 2.1. Update the component library, the design README and `docs/operations.md`. Verify that the stylesheet copies match.

## 3. Background collector and Codex

- [x] 3.1 Blocked by group 1. Add the `provider_limits` configuration. Verify defaults, an empty list, the `agy` alias, unknown providers, interval bounds and a file without the object.
- [x] 3.2 Blocked by 3.1. Add `internal/limits` with the adapter contract and the collector, and start it in continuous mode. Verify recent readings, backoff per provider, the time limit, shutdown during a read, and no reads with `--once` or `resume`. Add a boundary test.
- [x] 3.3 Blocked by 3.2. Add the Codex adapter. Verify with `internal/testcmd` for one and several buckets, other window lengths, a missing login, malformed and oversized answers, and that no account identifier leaves the adapter.
- [x] 3.4 Blocked by 3.3. Document the configuration in `docs/tool-setup.md` and the sources in `docs/operations.md` and `docs/architecture.md`. Verify the example against the configuration tests.

## 4. Antigravity

- [x] 4.1 Blocked by group 3. Add the adapter for the answer recorded in `design.md`. Verify both groups, a missing share, an unused window, a missing reset, a plan with only a weekly window and that it never runs unless it is listed. Document the policy risk.

## 5. Claude while idle

- [x] 5.1 Blocked by group 3. Add the adapter for the answer recorded in `design.md`. Verify the percentage unit, an ignored `weekly_scoped` window, a result with turns or cost, a missing report, an API-key login and that a recent reading from a run prevents the read. Document it.

## 6. Only reported windows on the page

- [x] 6.1 Draw on a row only the windows that its reading contains, with the bar on the five-hour window or else the weekly one. A row without a reading stays unchanged. Verify in both views with weekly-only, five-hour-only, both, an unknown share, no reading, no known window, paused, stale, ahead of pace and full rows.
- [x] 6.2 Blocked by 6.1. Update the component library, the design documents, `docs/operations.md` and the `dashboard-sections` rows requirement. Verify that the stylesheet copies match.

## Workflow follow-up

- Maintainer acceptance: compare the rows with each provider's own usage view, on a phone and a wide screen, in the live and offline views.
- Archive this change after `dashboard-sections` and add the finished work to the roadmap.
