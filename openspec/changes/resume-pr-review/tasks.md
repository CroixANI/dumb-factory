# Tasks

Each task includes Go standard-library unit tests and the repository checks `gofmt -l .` (empty), `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...` and `go build ./...`. Dependencies below use local task numbers. Release assignment is deferred.

## 1. Recovery evidence

- [x] 1.1 Add bounded GitHub history and eligibility reads. Test pagination, missing pages, ownership, forks, duplicate claims, holds, conflicts and unknown mergeability with fake gh responses.
- [x] 1.2 Parse legacy review and escalation pairs. Test a sanitized #116 fixture, edited comments, mismatched SHAs, spoofed authors and exhausted rounds. Blocked by 1.1.
- [x] 1.3 Add versioned private per-PR records under repository ownership and document their lifetime. Test atomic replacement, corruption, isolation and retention with temporary directories. Blocked by the repository lock in progress-and-cost-dashboard.
- [x] 1.4 Record normal review phases, effect markers and confirmations. Inject failures around comments, pushes and promotion and verify ordinary review stays bounded. Blocked by 1.3. Done (R23g-R23l): the ordinary issue review writes interim records for the round start, verdict, fix start, review and escalation comments, fix and conflict repair pushes, the approval with its Ready promotion, the automation-stopped label and the kind and reason of an escalation. Each intent is saved before the write and confirmed only after proof, and Ready, merge or closure retires the record. A record from a fully instrumented run names positive coverage and is a candidate for later reconciliation; the claim lapses when the run goes on without recording, an unknown or missing claim is never a candidate, and a record never authorizes a replay or proves absence. Left to later tasks: deriving the next action and settling unconfirmed writes (2.1), label ownership evidence and removal (2.1, 2.3). Writers outside the ordinary review (merge monitoring, conflict resume, idle reconciler) neither read nor lapse records.

## 2. Targeted continuation

- [x] 2.1 Derive the pending action from remote evidence and local records. Table-test every design row, reduced budgets, ambiguous writes and foreign commits. Blocked by 1.2 and 1.4. Done (R23m-R23n): a pure proof that an active hold label is the automatic technical handoff (`ProveTechnicalHandoff`) and a pure decision (`DecideResume`) of one next step or one specific refusal from the fresh evidence, the verified claim, the complete history, the record load result (only a missing record permits the legacy pair) and the configured maximum. It keeps every eligibility gate, lifts only the proven label, compares a covered record with fresh reads (exact comment markers and IDs, head chains of fix and repair pushes, foreign commits, a review the history already shows) and applies the lower of the recorded and configured budget. Left to later tasks: executing any step, settling a write by a fresh postcondition read right before it, label removal (2.2, 2.3). Known gaps: a failed push or an unproven Ready write lapses its record, so only an interruption such as a shutdown leaves a covered one to resume; a record that escalated but lost its label write, and any unsettled push or Ready beside an escalation, are refused; a later round's record no longer holds the escalation, so the executor must keep the `HandoffProof` of the decision for the label cleanup.
- [ ] 2.2 Prepare the verified branch and run the pending fix or review through existing quota handling. Use local Git fixtures to verify fast-forward safety, preserved OpenSpec marks, cancellation and retention of dirty work. Blocked by 2.1 and harness-rate-limit-pause.
- [ ] 2.3 Reconcile publication and technical label cleanup. Verify repeated requests after a crash produce one comment per round, no duplicate pushes, no clearing of human holds and no automatic merge. Blocked by 2.2.

## 3. Scheduler and CLI

- [ ] 3.1 Implement the private mailbox and generation-bound acknowledgements. Test malformed requests, unsafe paths, owner changes, timeouts and expiry with a fake clock. Blocked by 1.3.
- [ ] 3.2 Integrate admission, slot accounting and sanitized telemetry with the continuous owner. Race duplicate requests against discovery, merge monitors, full slots and shutdown. Verify single-batch isolation. Blocked by 2.3 and 3.1.
- [ ] 3.3 Add resume argument parsing, targeted foreground execution, client dispatch and operator documentation. Test exit codes, lock errors, lost replies and absence of unrelated work. Blocked by 3.2.

## 4. Integration

- [ ] 4.1 Exercise the #116 recovery end to end with fake harnesses and fake gh, both with a running owner and after restart. Verify one fix, round 2/3 on the new SHA, Ready and correct cleanup. Cross-build with CGO_ENABLED=0 for linux/amd64, linux/arm64, darwin/amd64, darwin/arm64 and windows/amd64. Blocked by 3.3.
