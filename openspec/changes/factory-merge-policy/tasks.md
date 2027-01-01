# Tasks

Every task needs unit tests and the `AGENTS.md` checks: `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

## 1. Configuration

- [ ] 1.1 Add the optional `merge_policy` block (`mode`, `method`, `safe_paths`, `protected_paths`, `small_change_lines`, `large_change_lines`) with defaults and validation, and document it in the configuration reference of `docs/tool-setup.md`. Verify with configuration tests for a missing block, each mode, an unknown mode, limits in the wrong order and an invalid pattern, and with the documented example test.

## 2. Facts and assessment

- [ ] 2.1 Add path pattern matching and the built-in protected list. Verify with table tests for `*`, `**`, a pattern without a slash, a path in both lists and each built-in entry.
- [ ] 2.2 Collect the path facts of a head from Git: changed paths, old paths of renames, symbolic links, submodules and binary files. Verify with tests on temporary repositories, including a rename out of a protected folder and a failed read. Blocked by 2.1.
- [ ] 2.3 Add the assessment as a pure function from the path facts, the line counts, the review facts and the limits to a tier, its reasons or a missing fact. Verify with a table test that covers every scenario of the tier rules, review facts and undetermined facts in the spec. Blocked by 2.1.

## 3. Record and report

- [ ] 3.1 Add the assessment record and the merging party to the store through the telemetry writer. Verify with tests for a write, a restart, a second head of the same pull request and a record from an earlier version. Blocked by 2.3.
- [ ] 3.2 Assess an issue pull request at the Ready transition and on a head change in `report` and `merge` modes, keep the review result across a branch update by the factory, and post one comment per head from a template. Document the assessment and `report` mode in a new "Merge policy" section of `docs/operations.md`. Verify with delivery tests for `off`, a new head, a restart without a second comment, an archive pull request and a missing fact. Blocked by 2.2 and 3.1.

## 4. Merge

- [ ] 4.1 Check the repository readiness requirements at startup and when the base branch rules are read again, log each unmet requirement by name, and fall back to `report` behavior. Verify with tests for each unmet requirement and an unreadable rule. Blocked by 3.2.
- [ ] 4.2 Merge a `low` pull request in the wait for merge after fresh reads, with `--match-head-commit` and the configured method, and handle a refused merge. Record the merging party. Extend the "Merge policy" section with `merge` mode, the refusal reasons and the rollback, add the GitHub permissions and the ruleset note to `docs/repo-setup.md`, and update the roadmap entry for merging low-risk pull requests. Verify with delivery tests using `internal/testcmd` for running checks, a moved head, a hold label, a `medium` tier, a blocked merge state and three refusals, and confirm that no test command line holds `--admin` or `--auto`. Blocked by 4.1.

## 5. Dashboard and statistics

- [ ] 5.1 Show the latest assessment and the merging party on the task page, and describe it in `docs/dashboard.md`. Verify with dashboard tests for a `low` tier merged by the factory, a `high` tier and a task without an assessment. Blocked by 3.1.
- [ ] 5.2 Show merged pull requests by tier and merging party on the statistics page, and describe the figures in `docs/statistics.md`. Verify with statistics tests for a mixed period and for pull requests from before the feature. Blocked by 3.1.

## Workflow follow-up

- Run this repository in `report` mode and compare the assessments with the maintainer's decisions before `merge` mode is enabled.
- The maintainer removes the required approval from the `protect-main` ruleset. The factory and the agents do not change rulesets.
- Archive the change after the maintainer accepts it.
