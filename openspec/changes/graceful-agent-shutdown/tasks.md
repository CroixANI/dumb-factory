# Tasks

Every task is one pull request with unit tests, its documentation and the AGENTS.md checks: `gofmt -l .`, `golangci-lint run ./...` (2.16.0), `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`. Until 3.1 the first signal keeps cancelling execution in production.

## 1. Foundation

- [ ] 1.1 Add the shutdown controller with scheduling and execution contexts, turn admission and the typed stopped-by-shutdown result. Gate every headless run and ACP prompt, including retries and calls outside `providerGate.invoke`. End merge, quota and retry waits when scheduling stops. Test concurrent admission with deterministic barriers, a refused turn without provider failure, cooldown or spent budget, repeated signals and forced cancellation.
- [ ] 1.2 Start agents and the host commands of delivery in their own process group and terminate the whole group or job on forced cancellation. Test on Linux, macOS and Windows that an interrupt to the factory's foreground group does not reach an agent and that cancellation ends a grandchild. Extend the macOS and Windows CI job to run these tests.

## 2. Delivery

- [ ] 2.1 Blocked by 1.1. Publish a finished implementation during a drain as a Draft, or as a normal PR without a reviewer, and save the round 1 review record. Accept that Draft in resume. Test the resume decision and an offline CLI run from the Draft to verified Ready, a record that cannot be saved, a failed push, a conflict with `main` and retained edits.
- [ ] 2.2 Blocked by 2.1. Deliver a finished review or fix during a drain and stop before the next turn. Test a request for changes, an approval with and without a new conflict, a fix push, a lost comment response and resume from each state without a repeated comment, fix or push.
- [ ] 2.3 Blocked by 2.2. Deliver finished conflict repairs, CI repairs and archives during a drain. Save a review record when a review must follow. Test that a refused repair spends no attempt, that a repaired Draft can be resumed and that the next start finds the archive PR without creating another.

## 3. Integration

- [ ] 3.1 Blocked by 1.2 and 2.3. Connect the first and second signal to continuous, `--once` and foreground resume runs. Stop idle work, outcome settlement and limit reads on the first signal. Test mixed slots, both completion orders, a signal during discovery, the final `--once` report and all exit codes. Update `README.md`, `docs/architecture.md`, `docs/operations.md`, `docs/tool-setup.md` and `docs/first-run.md`, including service manager settings.
- [ ] 3.2 Blocked by 3.1. Publish the `draining` status and show it in the log, both dashboard views and the hub. Keep the heartbeat and the live dashboard running during a drain. Test the duplicate launch report, the remaining slots, a hub that reads `draining` and the final `stopped` snapshot. Update `docs/operations.md`.
