# Tasks

Every implementation PR requires unit tests and the AGENTS.md checks. Run `gofmt -l .`, `golangci-lint run ./...` (2.16.0), `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. Admission and execution

- [ ] 1.1 Add the two-phase controller and test concurrent admission, repeated signals and forced cancellation with deterministic barriers, including timeout versus drain.
- [ ] 1.2 Gate headless starts and ACP turns, including session reuse. Test long turns, handshake cancellation and submission consumption with internal/testcmd. Blocked by 1.1.
- [ ] 1.3 Isolate CLI, ACP and execution, verification and preservation host processes including Git and gh and verify first and second interrupts on Linux, macOS and Windows. Return a typed result for confirmed or uncertain writer termination without persisting it. Test an escaped Unix descendant in a separate session and both results. Test Windows job containment, surviving grandchildren and containment failure. Signal the whole foreground group during host commit. Blocked by 1.2.

## 2. Durable handoff

- [ ] 2.1 Store pending results atomically with writer state, optional attempt and target, checkout identity and stable IDs. Protect unpublished refs and dirty worktrees through cleanup. Test record reuse, disk failures, abort during persistence and retained paths without startup scanning or recovery commands. Blocked by 1.1.
- [ ] 2.2 Rebuild claims before assignment without continuing pending work. Persist uncertain termination from 1.3 through the store from 2.1. Scan for missing checkpoints before pruning and quarantine them. Implement recover --confirm-stopped, --requeue and --ack and test duplicate, stale and crash-interrupted acknowledgements. Test stale revisions, changed approvals, first and second signals during writes, explicit resume exit codes, uncertain writes and duplicate prevention. Test stable IDs across restarts, quarantine clearance with known and unknown attempts, live writers, and replaced, moved and missing paths. Test identified and unidentified targets, conflicting targets, review leftovers and startup exit 1 with lock release. Blocked by 1.3 and 2.1.
- [ ] 2.3 Preserve implementation and archive results before publication. Test commit and push from the checkout followed by acknowledgement, moved and missing workspaces, durable holds, explicit requeue, host-managed edits, agent-created PRs and manual handoff without a PR through restart and slot release. Blocked by 1.2 and 2.2.
- [ ] 2.4 Preserve review, fix and resume results before follow-up actions. Test verdicts, commits and interrupted submissions. Blocked by 1.2 and 2.2.
- [ ] 2.5 Preserve CI and conflict repairs. Test retry accounting and cancellation before push. Blocked by 1.2 and 2.2.

## 3. Integration

- [ ] 3.1 Wire signals into continuous, once and resume entry points. Stop dispatch, watchers, quota waits and idle actions. Test mixed slots, reverse completion order and exit 0 when the first signal cancels continuous or once discovery with no work. Test exit 1 for an earlier discovery failure or a second signal. Verify that restart never continues pending work. Blocked by 1.3 and 2.3–2.5.
- [ ] 3.2 Report draining slots and final outcomes in logs and the dashboard. Test continuous and interrupted once reports and exit codes, writer flush, exit codes and lock lifetime. Blocked by 3.1.
- [ ] 3.3 Update architecture, runtime and operations documentation. Document manual publication or explicit requeue after a clean stop with unpublished work. Verify recovery, supervisor settings and forced stop on isolated installations. Blocked by 3.2.
