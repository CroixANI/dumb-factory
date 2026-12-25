# Deferred Phase 5 proposals

See the [roadmap](roadmap.md#phase-5-backlog) for all five items. Keep these briefs in `docs/` until their promotion criteria are met. Release planning uses the active OpenSpec change list. Milestone archival checks change paths from the milestone description and its Feature issue bodies against `origin/main`.

## R24. Nonblocking archive reconciliation

**Intended OpenSpec ID** `nonblocking-archive-reconciliation`

**Motivation.** The coordinator runs idle reconciliation inline. While it waits for an archive PR to merge, it cannot poll for newly eligible issues. With `--once`, the final idle pass can also wait for that PR. See the [factory loop](../internal/factory/factory.go), [milestone reconciler](../internal/release/milestone.go) and [archive delivery](../internal/delivery/archive_delivery.go).

**Promotion criteria.** Record an archive wait that delays eligible work for a later release. Record when that work became eligible, when dispatch resumed and what held it up. Agree on idle admission and `--once` behavior before writing a spec.

**Non-goals.** Ordinary issue PR slot reuse belongs to [release-slots-for-ready-prs](../openspec/changes/archive/2026-12-24-release-slots-for-ready-prs/proposal.md). Preserve human merge authority and the checks before milestone closure.

**Open decisions.** When can dispatch resume during archive preparation or while the PR is open? When does the next pass check the PR again? What does `--once` report for a pending or failed archive? How does reconciliation recover after cancellation or restart?

**Verification.** Reproduce the delay with an open archive PR and an issue that becomes eligible during the wait. Measure time to dispatch with the PR still open and compare it with the agreed target. Check `--once` exit and report for each agreed outcome. Repeat reconciliation after restart. Check for duplicate archive PRs and verify that the milestone stays open until the required archive and eligibility checks pass.

## R25. Incremental telemetry aggregates

**Intended OpenSpec ID** `incremental-telemetry-aggregates`

**Motivation.** After a full run update, the writer can scan all runs, recompute aggregates and sort finished runs before it limits recent history. Recovery also loads run summaries. A large history can make these operations slow. See the [writer](../internal/store/writer.go), [aggregate calculation](../internal/store/aggregate.go) and [recovery](../internal/store/recover.go).

**Promotion criteria.** Benchmark snapshot publication and startup recovery at run counts and update rates that represent operator use. Record elapsed time, memory use and dropped updates. Agree on a target based on the operation that shows degradation.

**Non-goals.** Preserve storage formats, retention policy, the single writer and dashboard totals. A database or dashboard redesign is outside this brief.

**Open decisions.** Which part of publication needs incremental updates? Is startup recovery a separate problem? What can the writer rebuild after restart, and at what cost?

**Verification.** Compare publication time, recovery time, memory use and dropped updates with the baseline on the same fixtures. Check results against a full recomputation after repeated or replaced summaries and after restart. Check recent run order and the distinction between absent metrics and measured zeros. Use the agreed target to judge the result.

## R27. Configurable issue selection

**Intended OpenSpec ID** `configurable-issue-selection`

**Motivation.** The factory selects eligible issues by ascending issue number. The selection loop checks eligibility and reads blocker information as needed. A second order may help a repository whose priorities differ from issue creation order. See [issue selection](../internal/factory/selection.go) and [scheduling rules](../internal/scheduling/issues.go).

**Promotion criteria.** Record a repository case where the default order selects eligible work in the wrong order for the operator. Supply a sample queue and its expected order. Agree on priority rules, tie breaks and how to handle missing priority data.

**Non-goals.** Changes to eligibility, dependency rules, exclusions and PR claims are outside this brief. Preserve the current default order.

**Open decisions.** What priority data is needed? How does the operator select the strategy? Does the strategy require more GitHub reads, and what happens if those reads fail?

**Verification.** Run the same queue with the default and proposed orders. Check exact issue numbers and order for each slot limit, including ties and missing data. Include blocked, claimed, excluded and unverified issues. Count GitHub reads and verify that blocker checks stop when the available slots are filled.
