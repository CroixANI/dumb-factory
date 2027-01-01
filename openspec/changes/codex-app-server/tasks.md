# Tasks

Each numbered engineering task is one PR with tests. Estimates cover changed lines of code and tests, excluding test data. Use synthetic fixtures and `internal/testcmd`. Keep both opt-ins unavailable until their respective wiring tasks. Maintainer steps require separate permission for live runs and never receive `agent:ready`.

Run the [repository checks](../../../AGENTS.md#before-opening-a-pull-request) for every PR. Require empty `gofmt -l .` output, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -short -race ./...`, `go build ./...` and `CGO_ENABLED=0 go build ./...`.

Dependencies use task IDs until the release graph assigns issue numbers. Keep the protocol and observation tests in separate files. Serialize edits to review and coder routing. Coordinate changes to the runtime and setup guides with session usage and tool version reporting.

## 1. Protocol and isolation

- [x] 1.1 Add a versioned offline Codex peer and sanitized fixtures from the candidate CLI schema. Exercise the peer with a scripted initialization, thread, tool and terminal exchange. Document how to regenerate and check the fixture without a model call. Estimate 240 lines.
- [x] 1.2 Blocked by 1.1. Implement bounded stdio framing and request correlation. Test fragmented frames, duplicate keys, overflow in both directions, conflicting IDs, notifications and early EOF. Estimate 340 lines.
- [x] 1.3 Blocked by 1.2. Launch the configured executable under process containment and negotiate initialization. Test the exact arguments, working directory, peer version, blocked streams, stderr flooding, startup cancellation and child cleanup. Estimate 330 lines.
- [x] 1.4 Blocked by 1.3. Build the private launch configuration with a single attempt-bound MCP child. Test hostile project configuration, ambient servers, concurrent registrations, paths with spaces, rejected isolation and removal on startup failure. Estimate 340 lines.
- [x] 1.5 Blocked by 1.4. Start and verify the ephemeral read-only thread. Test default and requested model and effort, wrong directory, writable or networked sandbox, interactive policy and failure before any assignment. Estimate 300 lines.
- [x] 1.6 Blocked by 1.5. Verify the complete thread-scoped MCP inventory. Test pagination, missing pages, repeated cursors, unready or additional servers, a wrong schema and the other role's tool. Estimate 260 lines.

## 2. Turn outcome and observations

- [x] 2.1 Blocked by 1.6. Start one turn and match start, item and terminal events. Reject approval and input requests. Test early events, wrong identities, duplicate completion, failed and interrupted turns and ignored informational notifications. Estimate 350 lines.
- [ ] 2.2 Blocked by 2.1. Gate acceptance on the assigned MCP item, typed result and terminal state. Test a valid submission, text alone, missing or duplicate submissions, stale identity, tool failure, failure after submission and an oversized error followed by success. Estimate 320 lines.
- [ ] 2.3 Blocked by 2.2. Revoke authority on cancellation and bound interrupt, shutdown and cleanup. Test the correct interrupt IDs, cancellation before the turn ID, late success, an unresponsive peer, a surviving child and cleanup failure. Estimate 340 lines.
- [ ] 2.4 Blocked by 2.1. Normalize cumulative counters independently of turn control. Test the 40, 100, 100 example in the spec, cache and reasoning subsets, missing baselines, regressions, overflow, unknown cost and separate child usage. Estimate 240 lines.
- [ ] 2.5 Blocked by 2.3 and 2.4. Connect sanitized attempt and tool observations to the existing writer. Test concurrent slots, duplicate items, failed and canceled attempts, retry totals, unknown metrics and absence of sensitive sentinels in logs and history. Update the telemetry reference. Estimate 360 lines.

## 3. Read-only review

- [ ] 3.1 Blocked by 2.5. Adapt the pinned assignment and reviewer instructions for `submit_review`. Test procedure selection, truncated path lists, a dirty checkout, mismatched head, malformed findings, request for changes and approval with no coder authority. Estimate 300 lines.
- [ ] 3.2 Blocked by 3.1. Route initial review, re-review and authorized resume through the adapter. Recheck checkout and PR revisions before acting. Test a moved base, changed head, closed PR, uncertain readback, preserved round budget and no headless replay. Estimate 350 lines.
- [ ] 3.3 Blocked by 3.2. Enable reviewer selection at startup and resume. Test legacy settings, wrong providers, a headless coder, ACP compatibility and CLI rollback. Document a working configuration, isolation prerequisites, timeout and supervised review trial in the setup and operations guides. Estimate 260 lines.
- [ ] 3.4 Blocked by 3.3. Maintainer only. Qualify a disposable read-only review on the installed CLI. Check effective settings, tool isolation, read-only enforcement, a submitted verdict, reported usage and interruption. Record version, platform and outcome without session contents. Stop on any unverified boundary.

## 4. Issue coding and review fixes

- [ ] 4.1 Blocked by 3.4. Add the scoped edit policy and `submit_result` assignment. Test per-issue overrides, extra write roots, network access, Git metadata protection, a mismatched branch, a non-null PR URL and an attempt to submit a verdict. Estimate 320 lines.
- [ ] 4.2 Blocked by 4.1. Connect implementation to host-managed edits. Test the exact file list, moved head, altered index, setup failure, declared checks, bounded check repair and retention after failure. Estimate 340 lines.
- [ ] 4.3 Blocked by 4.2. Route review fixes and authorized resumed fixes to fresh attempts. Test a changed comment, stale PR head, changed worktree, fresh result authority, guarded push and an unchanged round budget. Estimate 340 lines.
- [ ] 4.4 Blocked by 4.3. Verify admission and recovery across interruptions. Test drain, forced stop, restart after partial edits, a pending push, exhausted repair budget and a provider pause without duplicate effects. Update recovery instructions. Estimate 300 lines.
- [ ] 4.5 Blocked by 4.4. Enable coder selection. Test legacy and mixed roles, unsupported combinations, the effective coder deadline and headless routing for archives, CI fixes and conflicts. Document role settings, rollback and coder qualification. Update the architecture diagrams and runtime comparison. Estimate 270 lines.

## 5. Integration and acceptance

- [ ] 5.1 Blocked by 4.5. Run the offline CLI through implementation, independent review, a requested fix and re-review. Verify fresh attempt identities, single publication, usage totals, cleanup and no credential or prompt leaks. Check builds on all five release targets. Estimate 350 lines.
- [ ] 5.2 Blocked by 5.1. Maintainer only. Qualify a disposable issue and review fix with the installed CLI. Compare progress and counts with the harness, interrupt a separate edit, verify retained work and switch a future run back to headless. Record the tested versions, limitations and results in the operator guide.
