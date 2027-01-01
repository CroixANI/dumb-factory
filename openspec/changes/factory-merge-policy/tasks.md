# Tasks

Every task needs unit tests and the full `AGENTS.md` check list: `gofmt -l .`, `golangci-lint run ./...` (2.16.0), `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. Configuration

- [ ] 1.1 Add the optional `merge_policy` block (`mode`, `method`, `safe_paths`, `protected_paths`, `small_change_lines`, `large_change_lines`) with defaults and validation, including the pattern grammar, and document it in the configuration reference of `docs/tool-setup.md`. Verify with configuration tests for a missing block, each mode and method, an unknown mode, limits in the wrong order and each kind of invalid pattern, and with the documented example test.

## 2. Facts and assessment

- [ ] 2.1 Add path pattern matching, the built-in protected list and the classification of a file as protected, safe or neither. Verify with table tests for `*`, `**`, a pattern without a slash, letter case, a path in both lists, a rename out of a protected folder, a rename into a safe folder, a deleted file and each built-in entry. Blocked by 1.1.
- [ ] 2.2 Add the protected skill files: the selecting path and the resolved file of every skill that the factory would select under the loaded configuration. Verify with tests for a configured path, an override, a legacy skill and a symbolic link to another file of the repository. Blocked by 2.1.
- [ ] 2.3 Read the inventory of changed files of a head from Git: status, both paths, both modes, binary files, submodules and the added and deleted lines of every file. Verify with tests on temporary repositories for an added file, a deletion, a rename, a mode change between two existing entries, a symbolic link, a submodule, a binary rename, a nested protected folder and a failed or oversized read.
- [ ] 2.4 Add the assessment as a pure function from the inventory, the test line counts, the delivery facts and the policy to a tier with its reasons, or to a missing fact. Verify with a table test that covers every scenario of the tier rules, the medium rules and the undetermined facts in the spec. Blocked by 2.1 and 2.3.
- [ ] 2.5 Read the inventory of the merge result of a head into a newer base head: compute the merge result locally and read the changed files between the base head and the result. Verify with tests on temporary repositories for an unrelated base change, a file that the base branch renamed into a protected folder, a file that the base branch deleted and a result that cannot be computed. Blocked by 2.3.

## 3. Assessment in the worker

- [ ] 3.1 Collect the delivery facts in the issue worker: whether its own request created the pull request and its own push published each head, the result of the declared checks on each head, the review verdicts and a repair flag. Verify with delivery tests for a fix round, a new review cycle after a CI repair, a check repair and a conflict repair before publication, a CI repair without a commit, a branch update by the factory, a push by a person, a head that returns after a push by a person, a pull request opened by the coder, a pull request found after a failed creation, a retried reviewer answer, a repair worker in a new process and a configuration without a reviewer. Blocked by 1.1.
- [ ] 3.2 Assess at the Ready transition and on a head change while the worker waits, and post the assessment comment from a template. Document the assessment and `report` mode in a new "Merge policy" section of `docs/operations.md`. Verify with delivery tests for each tier, a missing fact, the mode `off`, an archive pull request, `resume`, a `--once` run and a repository that is not ready. Blocked by 2.2, 2.4, 3.1 and 4.3.
- [ ] 3.3 Record the assessment in telemetry and show the latest assessment on the task page, with a description in `docs/dashboard.md`. Verify with store tests for a write, a second head and a record from an earlier version, and with dashboard tests for a `low` tier, a `high` tier, a missing fact and a task without an assessment. Blocked by 3.2.

## 4. Merge

- [ ] 4.1 Add the fresh GitHub reads for admission: the required status checks and the merge queue setting of the base branch, and the pull request with its complete labels and merge state. Verify with tests using `internal/testcmd` for a ruleset, classic branch protection, both together, a read that the account may not perform, a merge queue, each merge state and an incomplete label list.
- [ ] 4.2 Add the direct merge request for an expected head and method, and classify its result as merged, rejected with a reason or uncertain. Verify with tests for each result, and confirm that no command line holds `pr merge`, `--admin` or `--auto` and that no request enables auto-merge or enqueues.
- [ ] 4.3 Check repository readiness at startup and at each admission, and log each unmet requirement by name when the result changes. Verify with tests for each unmet requirement, a configuration file in the main checkout, and the unchanged startup refusal for a configuration with commands in a linked worktree. Blocked by 1.1 and 4.1.
- [ ] 4.4 Add the merge decision of the worker: it may merge only the head it delivered in one run, in continuous mode, while it waits in its slot, only if the posted comment for the head says that the factory merges, with a fresh admission and before the first shutdown signal. Verify with delivery tests for running checks, a moved head, a hold label, a removed required check, a failed comment, a repository that becomes ready after the comment, a repair that starts during the wait, a base branch that moved with and without an effect on the tier, a handed-off pull request, a `--once` run and a restart during the wait. Blocked by 2.5, 3.2, 4.2 and 4.3.
- [ ] 4.5 Handle the results of the merge request: a confirmed merge, three rejections with one comment, and an uncertain result with no second request. Record the merging party and an uncertain request. In the outcome reconciliation after a restart, keep a recorded factory merge, record an unknown party for a merged head with a recorded uncertain request, and another party otherwise. Verify with delivery and store tests for each result, for a lost response followed by a merge of the same head and for a lost response followed by a merge of another head. Blocked by 4.4.
- [ ] 4.6 Document `merge` mode: extend the "Merge policy" section with the readiness requirements, the refusal reasons, the residual race and the rollback; add the merge permission and the classic protection note to the token permissions in `docs/tool-setup.md`; add the ruleset note to `docs/repo-setup.md`; update the statements that the factory never merges in `README.md`, `docs/tool-setup.md`, `docs/repo-setup.md` and `docs/agent-runtime.md`; update the roadmap entry, including the deferred separate slot count. Verify that each claim matches the source and that the documentation tests pass. Blocked by 4.5.

## 5. Merge wait and statistics

- [ ] 5.1 Record the factory merge wait intervals in telemetry from the merge decision of the worker. Verify with store tests for the five scenarios of the `run-telemetry-store` delta and for a record from an earlier version. Blocked by 4.5.
- [ ] 5.2 Compute the human and the factory part of each merge wait in the statistics, subtract only human wait in quiet hours from the delivery time, and use only the human part in the merge signal. Verify with statistics tests for the scenarios of the `fleet-statistics` delta. Blocked by 5.1.
- [ ] 5.3 Show factory merge wait and the merged pull requests by tier and merging party on the statistics page and the merging party on the task page, and describe the figures in `docs/statistics.md` and `docs/dashboard.md`. Verify with page tests for a mixed period, a merged head that differs from the assessed head and pull requests from before the feature. Blocked by 3.3, 4.5 and 5.2.

## Workflow follow-up

- Run this repository in `report` mode and compare the assessments with the maintainer's decisions before `merge` mode is enabled.
- The maintainer reviews the initial `protected_paths` list in `design.md` and adds the merge policy code to it.
- The maintainer removes the required approval from the `protect-main` ruleset. The factory and the agents do not change rulesets.
- Coordinate with `declarative-blueprints`: a graph with a human gate excludes its pull request from this policy.
- Archive the change after the maintainer accepts it.
