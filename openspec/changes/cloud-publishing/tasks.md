# Tasks

Start after `fleet-hub` is implemented. Each task is one pull request with its tests and documentation. Before each pull request run the AGENTS.md checks: `gofmt -l .`, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -short -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. Remote pages

- [ ] 1.1 Store the versioned dashboard snapshot next to `dashboard.html` and describe it in `docs/operations.md`. Test that a page rendered after a JSON round trip equals the report, permissions, heartbeats, write failures and an unsupported version.
- [ ] 1.2 Blocked by 1.1. Add the remote mode to the repository dashboard and the overview with an allowlist. Test with marker values in every excluded field that none of them reaches the output, and that a new model field fails the test until it is classified.

## 2. Publisher

- [ ] 2.1 Blocked by 1.2. Write `docs/cloud-protocol.md` with fixtures and add `internal/cloudpublish` with its own protocol types. Test exact requests against the fixtures, compression, size limits, page order, intervals and removed repositories. Add boundary tests between the two outputs.
- [ ] 2.2 Blocked by 2.1. Add credentials, retries and the publishing lock. Test file permissions, `http` addresses, redirects, ignored bodies, `401`, `403`, `429`, timeouts, growing delays, a return after an outage and that logs contain no credential.
- [ ] 2.3 Blocked by 2.2. Connect `--cloud-url` and `--cloud-credentials` to the hub. Test local only, publishing only, both, incomplete settings, a slow site next to a responsive local page and shutdown. Document setup, published fields, risks and removal in `docs/operations.md` and add the flow to `docs/architecture.md`.

## 3. Integration

- [ ] 3.1 Blocked by 2.3. Add an end-to-end test with two factories, one hub and a test site that implements the protocol: publish, stop, outage, recovery and removal. Check that all five release targets build.

## Workflow follow-up

- The owner creates the repository `dumb-factory-cloud`. It gets its own OpenSpec change for the site, based on "Contract for the site" in `design.md`. Work on it can start after 2.1.
- The maintainer checks sign-in, a denied account, a revoked credential and a phone view on a deployed site before the feature is announced.
