## MODIFIED Requirements

### Requirement: OpenSpec archive PR before Milestone closure
When `auto_close_milestone` and `auto_archive_openspec` are both `true`, the system SHALL discover referenced OpenSpec changes from the Milestone description and its Feature issues, check which change directories still exist under `openspec/changes/<name>` on `origin/main`, and complete an archive PR before closing the Milestone.

#### Scenario: Active OpenSpec changes trigger an archive PR before closing Milestone
- **WHEN** `release/0.0.3` is eligible, references `openspec/changes/milestone-lifecycle-automation/`, and that directory still exists on `origin/main`
- **THEN** `dumb-factory` runs the coder with `archive_skill` inside a dedicated named worktree, publishes the archive PR from the host on branch `spec/archive-milestone-<M>` attached to Milestone `release/0.0.3`, waits for the PR to merge, and closes the Milestone only after the archive PR outcome is `merged`

#### Scenario: Existing open archive PR is reused without duplication
- **WHEN** `dumb-factory` restarts while an open PR already exists on head branch `spec/archive-milestone-<M>` for Milestone `#M`
- **THEN** `dumb-factory` does not launch a duplicate coder run or PR, waits on the existing open archive PR, and closes the Milestone if it merges

#### Scenario: Unmerged or failed archive PR blocks Milestone closure with cooldown
- **WHEN** the archive coder fails, host PR publishing fails, or the archive PR is closed without merging (`closed`)
- **THEN** `dumb-factory` leaves the Milestone open, logs the failure/outcome, and places that Milestone on a retry delay before retrying

#### Scenario: No active OpenSpec changes remaining closes Milestone directly
- **WHEN** `release/0.0.3` is eligible and either `auto_archive_openspec` is `false` or all referenced OpenSpec changes are already absent from `openspec/changes/` on `origin/main` (e.g. already archived)
- **THEN** `dumb-factory` closes Milestone `release/0.0.3` directly without creating an archive PR

## ADDED Requirements

### Requirement: Growing retry delay for failed milestone completion
The host SHALL delay the next completion attempt of a Milestone by `poll_interval` after its first failure and double the delay after each consecutive failure, up to one hour or `poll_interval` when that is longer. It SHALL count failures per Milestone in memory and clear the count and pending delay only when a successful listing of open release Milestones no longer contains that Milestone.

#### Scenario: Persistent failure
- **WHEN** archive completion of one Milestone fails repeatedly with `poll_interval` of 30 seconds
- **THEN** the delays are 30 seconds, 1, 2, 4, 8, 16 and 32 minutes and then one hour

#### Scenario: Recovery
- **WHEN** a Milestone is closed after earlier failures, is reopened and fails again
- **THEN** the delay starts again at `poll_interval`

#### Scenario: Closed by the maintainer
- **WHEN** the maintainer closes a failing Milestone, a successful listing of open release Milestones no longer contains it and the maintainer then reopens it
- **THEN** the factory attempts completion without waiting and counts failures from zero

#### Scenario: Renamed or deleted
- **WHEN** a failing Milestone is renamed away from `release/` or deleted
- **THEN** the next successful listing clears its count and pending delay

#### Scenario: Listing failure
- **WHEN** the listing of open Milestones fails
- **THEN** failure counts and pending delays stay unchanged

#### Scenario: Closure fails after the archive merged
- **WHEN** the archive PR merges and closing the Milestone then fails
- **THEN** the failure counts as consecutive and the delay keeps growing

#### Scenario: Restart
- **WHEN** the factory restarts while a Milestone has a long delay
- **THEN** it attempts completion without waiting and counts failures from zero

#### Scenario: Cancellation
- **WHEN** completion is canceled or a Milestone that is still listed stops being eligible
- **THEN** the failure count does not change
