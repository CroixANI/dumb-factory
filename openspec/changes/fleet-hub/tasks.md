# Tasks

Start after `dashboard-sections` is merged. Each task is one pull request with its tests and documentation. Before each pull request run the AGENTS.md checks: `gofmt -l .`, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. State data

- [x] 1.1 Add the factory folder and the UTC day summary to `state.json` and describe them in `docs/operations.md`. Test the day change on a heartbeat, equality with the daily aggregates, unknown and partial cost, a restart, and state files without the fields.

## 2. Fleet model

- [x] 2.1 Blocked by 1.1. Add `internal/fleet` with discovery, state rules and the immutable snapshot. Test logs and backups next to repositories, damaged and newer files, the newest provider limits, a crash, a future heartbeat, released PRs, an outdated day and unchanged files. Add a boundary test that forbids HTTP and dashboard imports.

## 3. Hub

- [ ] 3.1 Blocked by 2.1. Add `dumb-factory hub --ui` with the output interface, the overview page with its provider limits block and its JSON. Test exit codes, shutdown, methods, response headers, totals, filters, stale limits, unknown cost, escaping and a self-contained page. Document the command in the README and `docs/operations.md`.
- [ ] 3.2 Blocked by 3.1. Serve repository dashboards under `/r/<owner>/<repo>/`. Test the live proxy with a prefix, the saved report, a stopped factory with an open page, a foreign program on the port, an unspecified address, removed credentials and path traversal. Document loopback factories behind one hub port.

## 4. Integration

- [ ] 4.1 Blocked by 3.2. Add an end-to-end test with two factories and one hub: start, crash, stop and hub restart. Update the package table and diagram in `docs/architecture.md` and check that all five release targets build.
- [ ] 4.2 Blocked by 4.1. Maintainer acceptance, not for an agent: check the overview and a repository dashboard in both themes, at 360 pixels, on a wide screen and from a phone over a private network.
