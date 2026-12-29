# milestone-auto-release Specification

## Purpose

Defines opt-in completion handling for `release/*` Milestones: discovering active referenced OpenSpec changes, running an offline archive PR via a dedicated archive skill when enabled, waiting for the archive PR to merge, and closing the Milestone only once archiving succeeds.

## Requirements

### Requirement: Opt-in Milestone completion and OpenSpec archive configuration
The system SHALL provide `auto_close_milestone` (`bool`, default `false`), `auto_archive_openspec` (`bool`, default `false`), and `archive_skill` (`string`, default `.agents/skills/archive-milestone/SKILL.md`) settings in `config.json`.

#### Scenario: Safe defaults when omitted
- **WHEN** `config.json` omits `auto_close_milestone`, `auto_archive_openspec`, and `archive_skill`
- **THEN** `auto_close_milestone` and `auto_archive_openspec` default to `false` and `EffectiveArchiveSkill()` returns `.agents/skills/archive-milestone/SKILL.md`

### Requirement: Eligible `release/*` Milestone detection
The system SHALL only consider open Milestones whose title starts with `release/` and that have `closed_issues > 0` and `open_issues == 0`, evaluated only when all worker slots are idle.

#### Scenario: Non-release Milestone is ignored
- **WHEN** an open Milestone titled `Backlog` has `closed_issues == 3` and `open_issues == 0`
- **THEN** `dumb-factory` ignores it even when `auto_close_milestone` is `true`

#### Scenario: Milestone with remaining open issues is skipped
- **WHEN** an open Milestone titled `release/0.0.3` has `open_issues > 0`
- **THEN** `dumb-factory` does not archive or close it

#### Scenario: Empty Milestone with zero closed issues is skipped
- **WHEN** a newly created open Milestone titled `release/0.0.3` has `open_issues == 0` and `closed_issues == 0`
- **THEN** `dumb-factory` does not close it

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

### Requirement: Offline archive workflow skill
The repository SHALL include `.agents/skills/archive-milestone/SKILL.md` formatted per the Agent Skills Specification instructing an offline sandboxed coder to sync delta specs into `openspec/specs/`, move active changes into `openspec/changes/archive/YYYY-MM-DD-<name>/`, run required repository verification checks, report unstaged edits on `spec/archive-milestone-<M>`, and return structured JSON for host-side PR publishing.

#### Scenario: Archive skill enforces host-publish boundary
- **WHEN** `dumb-factory` invokes the coder with `archive_skill` for Milestone `#M` and active change list
- **THEN** the skill directs the coder to use the host-prepared branch without network calls (`git fetch`, `git push`, `gh`), sync delta specs cleanly into `openspec/specs/` without leaving delta section headers behind, move each change directory into `openspec/changes/archive/YYYY-MM-DD-<name>/`, run `AGENTS.md` checks, leave edits unstaged, and return `files`, `status`, `prUrl: null`, `branch`, `prTitle`, `prBody`, and `summary`

#### Scenario: Repeated archive attempt
- **WHEN** the archive branch already exists locally
- **THEN** the host may reuse it only when unoccupied and equal to or behind the verified base, preserving divergent commits for manual recovery

### Requirement: Fresh release eligibility
The host SHALL enumerate all release milestones and relevant issue pages and recheck eligibility immediately before closure.

#### Scenario: State changes while waiting for archive merge
- **WHEN** the milestone has been closed, lost its release title, gained open issues, lost all closed issues or cannot be refreshed
- **THEN** the host skips closure

#### Scenario: Archive verification
- **WHEN** automatic archiving is enabled and an archive PR merges
- **THEN** the host refreshes origin/main and verifies that all original and newly referenced changes are absent before closure, leaving the milestone open on incomplete data or remaining changes

### Requirement: Repository identity during archive PR lookup
The host SHALL validate the head and base repository names before using them to decide whether an archive PR belongs to the configured repository. A missing full name or a path component equal to `.` or `..` SHALL count as incomplete data.

#### Scenario: Malformed name during archive recovery
- **WHEN** a lookup after a quota pause returns an otherwise matching archive PR with a head of `../repo` or a base of `org/.`
- **THEN** the host retries the lookup before resuming the archive or reusing the PR

#### Scenario: Direct archive PR lookup for a repository with a leading dot
- **WHEN** `FindOpenArchivePR` is called directly for `org/.github` and an otherwise eligible archive PR lists `Org/.GitHub` as both its head and base repository
- **THEN** `FindOpenArchivePR` returns the matching PR with its original URL unchanged

#### Scenario: Confirmed identity conflict
- **WHEN** GitHub reports a deleted head repository on the archive branch or a different valid base repository for a matching head
- **THEN** the host reports an identity conflict and leaves the milestone open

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

### Requirement: Opt-in archive plan comparison
The factory SHALL provide an opt-in `compare_archive_plans` setting with a default of false. When enabled for a new automatic archive, it SHALL compare the Go plan with the host-verified coder commit on the same base, date and change selection.

#### Scenario: Compare a completed archive
- **WHEN** a new automatic archive has a verified coder commit and its inputs are available
- **THEN** the factory compares all changed paths, modes and contents and reports one outcome before conflict repair

#### Scenario: The archive is reused
- **WHEN** the milestone reconciler reuses an existing archive PR
- **THEN** the factory continues the existing wait without loading a snapshot or invoking a new coder for comparison

#### Scenario: The final assignment changes after quota revalidation
- **WHEN** the archive resumes with a new date or change selection
- **THEN** the comparison uses the assignment that produced the verified commit

### Requirement: Archive comparison is observational
The factory SHALL bound comparison work and record an explicit outcome in the archive run summary without file contents or raw paths. The comparison outcome SHALL leave existing verification, authorization and delivery decisions unchanged.

#### Scenario: Comparison cannot finish
- **WHEN** input is unsupported, checkout identity is ambiguous, or a read or budget fails
- **THEN** the comparison reports a bounded reason and the existing archive workflow continues under its normal rules

#### Scenario: Shutdown during comparison
- **WHEN** cancellation or drain is observed after the eligible archive reaches the comparison point
- **THEN** the factory skips or interrupts observation and records an unavailable outcome through normal run finalization

#### Scenario: The plan differs from the verified commit
- **WHEN** any planned path, mode or content differs or the commit includes an extra path
- **THEN** the factory reports a mismatch with bounded counts and applies no plan
