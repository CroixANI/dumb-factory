# Spec Delta

## MODIFIED Requirements

### Requirement: Bounded Draft PR review and fix loop
When a reviewer is configured, the system SHALL open the PR as a Draft, post a structured review comment after each round, re-invoke the coder in the same worktree on `request_changes` to commit and push fixes, and promote the PR to Ready for Review only upon `approve`.

#### Scenario: First-round approval promotes Draft PR to Ready
- **WHEN** a reviewer is configured, the host opens a Draft PR, and round `1` returns `verdict: "approve"`
- **THEN** the host posts the round `1/N` review comment on the PR, runs `gh pr ready` to mark the PR ready for review, and proceeds to `WaitForMerge`

#### Scenario: Request changes triggers coder fix in same worktree and re-review
- **WHEN** round `1` returns `verdict: "request_changes"` with comments and `round < max_rounds`
- **THEN** the host posts the round `1/N` review comment, invokes the coder in the same worktree with the review comments so it fixes them and commits on the same branch, pushes the new commit(s) to origin, and runs round `2` of review

#### Scenario: Operational stops are independent of Change Risk
- **WHEN** a terminal fix failure or exhausted review budget stops automation
- **THEN** the host reports the operational reason, preserves manual holds and uses `automation-stopped`
- **AND** the factory never assigns `needs-human-review` without an evaluated Change Risk strictly above the configured threshold. Risk scoring is outside this change.

#### Scenario: Exhausted review rounds stop automation
- **WHEN** the final round (`round == max_rounds`) still returns `verdict: "request_changes"` (or the reviewer fails with a non-quota error)
- **THEN** the host posts the final review/escalation comment, leaves the PR in Draft state, applies the `automation-stopped` label (creating it if absent, best-effort), and releases the slot without closing the PR or retrying the issue

#### Scenario: Quota reached during review or fix
- **WHEN** the reviewer or fix coder hits a quota limit in continuous mode
- **THEN** keep the Draft, preserve the current logical round and findings, and retry only the interrupted step after recovery without duplicate comments or escalation solely due to the limit
- **AND** revalidate the PR and expected published SHA before resuming, stop on closure or merge, and request human attention on an unexpected head change
