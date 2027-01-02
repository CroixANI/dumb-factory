# Tasks

Each numbered task is one PR with tests and has its own issue under [#799](https://github.com/CroixANI/dumb-factory/issues/799). The tasks depend on each other in order. They have no release assignment. Use offline tests with `internal/testcmd` and a controlled clock.

Run the [repository checks](../../../AGENTS.md#before-opening-a-pull-request) for every PR: `gofmt -l .`, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -short -race ./...`, `go build ./...` and `CGO_ENABLED=0 go build ./...`.

[#798](https://github.com/CroixANI/dumb-factory/issues/798) is independent and blocks none of these tasks.

## 1. Contract and settings

- [x] 1.1 [#800](https://github.com/CroixANI/dumb-factory/issues/800). Define this change and add the settings model of a running factory without a caller. Test independent roles, provider transitions, reset, reload, rejection without partial change, relative programs borrowed from startup settings, no-op updates, temporary marks, unchanged inputs and earlier snapshots, and two independent factories.

## 2. Local commands

- [x] 2.1 [#801](https://github.com/CroixANI/dumb-factory/issues/801). Blocked by #800. Add the owner request path, factory selection and `agents`. Validate `switch` and `reload` at the owner and refuse them until their workers honor them. Test two owners with different startup files, missing and ambiguous identity, `--config` refusal, stale generations, duplicates, timeouts, shutdown, full slots, a reload source inside a linked worktree, and `agents` output with all five settings after an unconfirmed binary-only or transport-only switch. Keep `resume` and `--once` unchanged.

## 3. Reviewer

- [x] 3.1 [#802](https://github.com/CroixANI/dumb-factory/issues/802). Blocked by #801. Resolve the reviewer at each attempt and wake waiting reviews. Enable `switch reviewer` and its reset. Test a change before, during and after a review call and during a quota wait, a moved PR head, a closed PR, a pending comment, an unchanged round budget and a disabled reviewer.

## 4. Coder

- [x] 4.1 [#803](https://github.com/CroixANI/dumb-factory/issues/803). Blocked by #802. Resolve the coder for issue work, fixes, CI and conflict repairs and archives, and update dispatch. Enable `switch coder` and `reload`. Test retained worktrees, a closed ACP session, edits that need inspection, labelled assignments, actual attribution and a reload that fails for one role. Test partial edits in both directions:
  - From headless to headless, a fresh attempt continues with the edits.
  - From headless to Antigravity ACP with pending edits or a created branch, no coder starts. The edits, branch, HEAD and budgets stay unchanged, the path is reported, and the checkout survives cleanup and shutdown.
  - From Antigravity ACP to any transport, uncertain edits stay for inspection.

## 5. Quota coordination

- [x] 5.1 [#848](https://github.com/CroixANI/dumb-factory/issues/848). Blocked by #803. Add the single early attempt to the shared pause coordinator and keep results apart by model, without a caller in the running factory. Test competing slots and roles, a change at the deadline, a repeated request, a replaced grant, a failed probe, a late result of the former model, cancellation before launch, lost wake-ups, per-model deadlines and recovery without an operator change.
- [x] 5.2 [#804](https://github.com/CroixANI/dumb-factory/issues/804). Blocked by #848. Connect the coordinator to switch, reset and reload, waiting workers and the scheduler. Give each permit one owner. Separate a release before the provider call from a completed call for headless and ACP attempts, including a new task in a retained session. Test competing slots and roles, a switch at the deadline, a repeated request, an effort-only change, a failed probe, a late result of the former model, cancellation before launch and lost wake-ups through these paths. Also test these sequences:
  - A model change followed by an effort-only, binary-only or transport-only change before launch keeps exactly one early attempt, which uses the latest settings.
  - The same later change after the early attempt was used creates no second one.
  - A handoff refused for its partial edits leaves the early attempt unused.

## 6. Operator visibility

- [ ] 6.1 [#849](https://github.com/CroixANI/dumb-factory/issues/849). Blocked by #804. Refresh the existing agent row, the status data and `agents` with the `(temporary)` suffix. Keep the settings recorded for each attempt in the history. Test each role overridden alone, both and neither, a reset, a failed and a successful reload, a restart and an attempt that runs across a switch.
- [ ] 6.2 [#805](https://github.com/CroixANI/dumb-factory/issues/805). Blocked by #849. Document the commands, selection, quota behavior and limits. Run an offline scenario with two continuous factories, one with a custom file and one with the default file, through a switch, a paused review, a running attempt, a failed and a successful reload and a restart.
