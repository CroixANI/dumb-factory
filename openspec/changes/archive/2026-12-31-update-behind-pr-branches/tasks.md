# Tasks

## 1. Workers that wait for merge

- [x] 1.1 Add the rule, compare and update-branch calls to `internal/github`, the head verification to `internal/git` and a shared updater to `internal/delivery`. Connect it to merge waiting of issue, resumed and archive PRs. Keep accepted heads valid for CI and conflict recovery, change sizes and phase statistics. Document the behavior in `docs/`. Test a changed head, a conflict, an unreadable rule, an unknown result and both repairs after an update, and run all `AGENTS.md` checks.

## 2. PRs without a worker

- [x] 2.1 (Blocked by 1.1) Connect the shared updater to Ready PRs that released their slot and to idle reconciliation, also after a restart. Use no slot for an update. Keep the requesting `gh` account with each pending request and compare the commit author with it. Remove the planned note from `docs/operations.md`. Test handoff, a queued repair during an update, recovery after a restart, idle reconciliation and a changed `gh` account, and run all `AGENTS.md` checks.
- [x] 2.2 (Blocked by 2.1) Archive this change in the same pull request as 2.1.
