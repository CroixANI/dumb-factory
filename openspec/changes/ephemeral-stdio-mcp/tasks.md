# Tasks

Each item is one PR with offline unit tests and AGENTS.md checks (empty `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`). Translate dependencies into standalone `Blocked by #NNN` lines.

## 1. Protocol and isolation

- [x] 1.1 Share strict role-specific schemas with domain validation. Test both tools, nullable fields, rejection of MCP severity `high`, malformed payloads, duplicate keys, cross-role rejection and unchanged headless parsing.
- [x] 1.2 After 1.1, implement bounded MCP stdio handling. Test legacy initialization, modern discovery and inline calls, metadata, ping, IDs, notifications, malformed frames, EOF and protocol-only stdout.
- [x] 1.3 After 1.1, add private runtime attempt storage. Test atomic no-replace writes, parallel clients, stale and mismatched identities, unsafe paths, two repositories with issue 1, checkout reuse and cleanup failure.

## 2. Child and host boundary

- [ ] 2.1 After 1.2 and 1.3, dispatch the isolated mcp command before startup. Test the binary over pipes under an existing lock, bad flags, late writes, cancellation, stderr pressure and zero setup or GitHub calls.
- [ ] 2.2 After 2.1, provide scoped server configuration and host consumption for the ACP reviewer. Test failed terminal status after submission, denied tools, missing or invalid records, confirmed quota before missing result, ambiguous exit 3, fresh retries and no stdout fallback. Verify mixed headless roles. Run strict OpenSpec validation and all five CGO-disabled builds.
- [ ] 2.3 After 2.2, update the process diagram in `docs/architecture.md` and the attempt lifecycle in `docs/operations.md`. Cover both MCP revisions, role isolation, private result cleanup and failed submissions. Verify the exchange against protocol fixtures and check links.
