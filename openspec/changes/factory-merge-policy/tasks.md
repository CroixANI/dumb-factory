# Tasks

Every task needs unit tests and the full `AGENTS.md` check list: `gofmt -l .`, `golangci-lint run ./...` (2.16.0), `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. Configuration

- [ ] 1.1 Add the optional `merge_policy` block (`mode`, `method`, `safe_paths`, `protected_paths`, `small_change_lines`, `large_change_lines`) with defaults and validation, including the pattern grammar, and document it in the configuration reference of `docs/tool-setup.md`. Verify with configuration tests for a missing block, each mode and method, an unknown mode, limits in the wrong order and each kind of invalid pattern, and with the documented example test.

## 2. Facts and assessment

- [ ] 2.1 Add path pattern matching, the built-in protected list with the configured skill paths, and the classification of a file as protected, safe or neither. Verify with table tests for `*`, `**`, a pattern without a slash, letter case, a path in both lists, a rename out of a protected folder, a rename into a safe folder and each built-in entry. Blocked by 1.1.
- [ ] 2.2 Read the inventory of changed files of a head from Git: status, both paths, both modes, binary files, submodules and the added and deleted lines of every file. Verify with tests on temporary repositories for a rename, a deletion, a mode-only change, a symbolic link, a submodule, a binary rename, a nested protected folder and a failed or oversized read.
- [ ] 2.3 Add the assessment as a pure function from the inventory, the test line counts, the delivery evidence and the policy to a tier with its reasons, or to a missing fact. Verify with a table test that covers every scenario of the tier rules, the medium rules, the clean review facts and the undetermined facts in the spec. Blocked by 2.1 and 2.2.

## 3. Evidence and report

- [ ] 3.1 Add the durable evidence file per pull request with atomic writes: identity, heads, review verdicts, assessments and merge attempts, and a completeness marker after a failed write. Verify with store tests for creation, appends, a restart, a failed write and a file from an unknown schema version. Blocked by 1.1.
- [ ] 3.2 Write the delivery evidence from the host when it creates an issue pull request, publishes or accepts a head and receives a review verdict, in `report` and `merge` modes. Verify with delivery tests for a fix round, a new review cycle after a CI repair, a conflict repair, a branch update by the factory, a pull request opened by the coder and the mode `off`. Blocked by 3.1.
- [ ] 3.3 Assess a pull request at the Ready transition and on a change of head or policy while a worker holds its slot, and record the assessment. Verify with delivery tests for the exclusions in the spec, a new head, a changed policy after a restart, a missing fact and a failed record write. Blocked by 2.3 and 3.2.
- [ ] 3.4 Post the assessment comment from a template, once per assessment, with the replacement note. Document the assessment and `report` mode in a new "Merge policy" section of `docs/operations.md`. Verify with delivery tests for each tier, a missing fact, a restart without a change and a rollback to `report` mode. Blocked by 3.3.

## 4. Merge

- [ ] 4.1 Add the GitHub reads for admission: the base branch rules with the required checks and the merge queue setting, without a cache, and the pull request with its complete labels and merge state. Verify with tests using `internal/testcmd` for each merge state, an incomplete label list, an unreadable rule and a merge queue.
- [ ] 4.2 Add the direct merge request for an expected head and method, and classify its result as merged, rejected with a reason or uncertain. Verify with tests for each result, and confirm that no command line holds `pr merge`, `--admin` or `--auto` and that no request enables auto-merge or enqueues.
- [ ] 4.3 Check repository readiness at startup and at each admission, log each unmet requirement by name when the result changes, and fall back to `report` behavior. Verify with tests for each unmet requirement, including a configuration file in the main checkout and in a worktree. Blocked by 3.3 and 4.1.
- [ ] 4.4 Merge a `low` pull request from the slot worker's wait for merge after a fresh admission, with the attempt record, the limit of three, the attribution and no merge after the first shutdown signal. Verify with delivery tests for running checks, a moved head, a hold label, a removed required check, a handed-off pull request, a `--once` run, `resume`, a restart with a slot, a lost response and three rejections across a restart. Blocked by 3.4, 4.2 and 4.3.
- [ ] 4.5 Document `merge` mode: extend the "Merge policy" section with the readiness requirements, the refusal reasons, the residual race and the rollback; add the GitHub permissions and the ruleset note to `docs/repo-setup.md`; update the statements that the factory never merges in `README.md`, `docs/tool-setup.md`, `docs/repo-setup.md` and `docs/agent-runtime.md`; update the roadmap entry. Verify that each claim matches the source and that the documentation tests pass. Blocked by 4.4.

## 5. Telemetry, dashboard and statistics

- [ ] 5.1 Record the factory merge wait intervals and the merging party in telemetry. Verify with store tests for the three scenarios of the `run-telemetry-store` delta and for a record from an earlier version. Blocked by 4.4.
- [ ] 5.2 Show the latest assessment and the merging party on the task page, and describe it in `docs/dashboard.md`. Verify with dashboard tests for a `low` tier merged by the factory, a `high` tier, a missing fact and a task without an assessment. Blocked by 3.3.
- [ ] 5.3 Show factory merge wait apart from human wait and the merged pull requests by tier and merging party on the statistics page, and describe the figures in `docs/statistics.md`. Verify with statistics tests for the scenarios of the `fleet-statistics` delta, a mixed period, a merged head that differs from the assessed head and pull requests from before the feature. Blocked by 5.1.

## Workflow follow-up

- Run this repository in `report` mode and compare the assessments with the maintainer's decisions before `merge` mode is enabled.
- The maintainer reviews the initial `protected_paths` list in `design.md` and adds the merge policy code to it.
- The maintainer removes the required approval from the `protect-main` ruleset. The factory and the agents do not change rulesets.
- Coordinate with `declarative-blueprints`: a graph with a human gate excludes its pull request from this policy.
- Archive the change after the maintainer accepts it.
