# Tasks

Each checkbox maps to one GitHub Task. Dependencies below refer to task IDs. Run all AGENTS.md checks for each PR. Keep Go stdlib only. PR #55 already covers C3.

## 1. Harnesses and attribution

- [x] 1.1 Add provider dispatch and shared schema helpers in internal/runner for Claude, agy and Codex. Validate coder and reviewer payloads (M6). Test fake binaries, flags, Codex file cleanup, unknown providers, legacy config and contradictory envelopes.
- [x] 1.2 Add CoderProvider to PublishOptions and apply canonical agent labels on host publication (L5). Test absent, existing, concurrent creation, empty provider and failed label operations without overwriting metadata.

## 2. Integration and documentation

- [x] 2.1 After 1.1 and 1.2, wire effective providers through issue, fix and archive runs. Test swapped harnesses, cross-platform builds, exit logging after idle and absence of false backoff in single-batch mode (L1, L2).
- [x] 2.2 After 2.1, update implement-issue and archive-milestone skills, docs/architecture.md and docs/tool-setup.md. Verify provider-specific Co-Authored-By examples, label conventions and an agy coder with Claude reviewer.

## 3. Host and lifecycle safeguards

- [ ] 3.1 After 2.1, validate actual branch, repository, push target and supplied PR identity for initial, archive and fix publication (C1). Test omitted branch, wrong checkout, refspec, protected branch, foreign PR and non-Draft review target with no unauthorized writes.
- [ ] 3.2 After 3.1, bind each review to the published SHA (C2). Test external pushes during review, local edits, failed head lookup and a successful second round on a new SHA. Preserve #55 privacy tests.
- [ ] 3.3 After 3.2, share cancellable host command execution across git and gh, bound cleanup, stop dispatch on cancellation and remove obsolete reviewer TODO (M1, M5, L3, L4). Test stalled commands, cancellation during fetch and active worker drain.
- [ ] 3.4 After 3.3, revalidate milestone eligibility and archive results before closure (M4). Test reopened issues, renamed milestones, remaining or new changes, refresh failures and successful closure.
- [ ] 3.5 After 3.3, paginate issue, PR, milestone and relationship queries and defer decisions on incomplete data (M2, M3). Test late-page dependencies, claims, children and archive references, transient failures and unsupported native fields.
- [ ] 3.6 After 3.4 and 3.5, aggregate single-batch results and document exit codes (M8). Test empty, mixed, escalated, failed fetch, failed idle and invalid argument cases. Verify continuous mode retries remain unchanged.

## 4. Conflict recovery

- [ ] 4.1 After 3.6, check mergeability before publication, review and Ready, then monitor through merge and route conflicts to the coder. Cover issue and archive PRs, resumed monitoring after slot release, bounded repair, cancellation, stale heads and re-review. Reproduce the adjacent task checkbox conflict from PRs #68 and #70 using local git fixtures.
