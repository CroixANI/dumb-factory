# Spec Delta

## Purpose

Decides which Ready factory pull requests the factory merges itself and which wait for a human, from recorded facts about the change and the repository.

## ADDED Requirements

### Requirement: Merge policy modes
The configuration SHALL accept an optional `merge_policy` block with a `mode` of `off`, `report` or `merge`. A missing block or a missing mode SHALL mean `off`. In `off` the factory SHALL assess nothing and merge nothing. In `report` it SHALL assess and report but never merge. In `merge` it SHALL also merge pull requests as the other requirements allow. An unknown mode or an invalid value in the block SHALL fail configuration loading.

#### Scenario: No block
- **WHEN** the configuration has no `merge_policy` block
- **THEN** the factory posts no assessment and a human merges every pull request

#### Scenario: Report mode
- **WHEN** the mode is `report` and a pull request is assessed as `low`
- **THEN** the factory records and posts the assessment and leaves the merge to a human

#### Scenario: Unknown mode
- **WHEN** the mode is `auto`
- **THEN** the factory refuses to start and names the field and the accepted values

### Requirement: Scope of the assessment
In `report` and `merge` modes the factory SHALL assess each issue pull request when it makes the pull request Ready, and again when the head changes while the pull request waits for merge. An assessment SHALL apply to one head. The factory SHALL NOT assess Milestone and Feature archive pull requests or pull requests that it did not open.

#### Scenario: New head
- **WHEN** a repair pushes a new head to an assessed pull request
- **THEN** the earlier assessment no longer applies and the factory assesses the new head

#### Scenario: Archive pull request
- **WHEN** a Milestone archive pull request becomes Ready
- **THEN** the factory posts no assessment and a human merges it

### Requirement: Changed lines
The assessment SHALL count the added and deleted lines of code, tests and other files between the merge base with the base branch and the assessed head. It SHALL NOT count documentation and test data. `small_change_lines` SHALL default to 20 and `large_change_lines` to 400. Both SHALL be positive integers, and the small limit SHALL be lower than the large limit.

#### Scenario: Documentation does not count
- **WHEN** a pull request changes 900 lines of documentation and 12 lines of code
- **THEN** the assessment counts 12 lines

#### Scenario: Limits in the wrong order
- **WHEN** `small_change_lines` is 500 and `large_change_lines` is 400
- **THEN** the factory refuses to start and names both fields

### Requirement: Path lists
The block SHALL accept `safe_paths` and `protected_paths` as lists of patterns relative to the repository root. `*` SHALL match within one path segment and `**` any number of segments. A pattern without a slash SHALL match a file name in any folder. A renamed file SHALL count under both its old and its new path. A path that matches both lists SHALL be protected.

#### Scenario: Safe pattern that covers a protected file
- **WHEN** `safe_paths` holds `*.md` and the pull request changes `docs/guide.md` and `AGENTS.md`
- **THEN** `docs/guide.md` is safe and `AGENTS.md` is protected

#### Scenario: Rename out of a protected folder
- **WHEN** a pull request moves `.github/workflows/ci.yml` to `ci/ci.yml`
- **THEN** the change touches a protected path

### Requirement: Built-in protected paths
The factory SHALL treat these paths as protected in every repository, and no configuration SHALL remove them: everything under `.github/`, `.agents/`, `.claude/`, `.codex/` and `.dumb-factory/`, and the files `CODEOWNERS`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.gitattributes` and `.gitmodules` in any folder.

#### Scenario: Two-line workflow change
- **WHEN** a pull request changes two lines in `.github/workflows/ci.yml` and the first review round approved it
- **THEN** the tier is `medium` with the reason that the change touches a protected path

#### Scenario: Repository skill override
- **WHEN** a pull request changes `.dumb-factory/skills/review-pr.md`
- **THEN** the change touches a protected path

### Requirement: Tier rules
The assessment SHALL assign the highest tier that any rule gives and SHALL list every rule that applied. More counted lines than `large_change_lines` SHALL give `high`. If no rule for `high` or `medium` applies, the tier SHALL be `low`.

#### Scenario: Large change
- **WHEN** a pull request changes 620 counted lines, 30 of them under `.github/`
- **THEN** the tier is `high`, and the assessment lists the large change and the protected path

#### Scenario: Small change outside safe paths
- **WHEN** a pull request changes 8 counted lines in `internal/store/model.go`, no rule for `medium` applies and round 1 approved it
- **THEN** the tier is `low`

#### Scenario: Larger change inside safe paths
- **WHEN** `safe_paths` holds `docs/**` and `internal/dashboard/static/**`, and a pull request changes 150 counted lines only under `internal/dashboard/static/`
- **THEN** the tier is `low`

### Requirement: Rules for the medium tier
Each of these SHALL give `medium`: a protected path in the change, a symbolic link, a submodule or a binary file in the change, more deleted than added test lines, a first review round that did not approve, an agent push after the first review round, and more counted lines than `small_change_lines` together with a path outside `safe_paths`.

#### Scenario: Ordinary change
- **WHEN** a pull request changes 150 counted lines in `internal/delivery/` and round 1 approved it
- **THEN** the tier is `medium` with the reason that the change is above the small limit outside safe paths

#### Scenario: Approved in the second round
- **WHEN** round 1 requested changes, the coder pushed a fix and round 2 approved
- **THEN** the tier is `medium` with the reasons that round 1 did not approve and that an agent pushed after it

#### Scenario: Tests removed
- **WHEN** a pull request of 15 counted lines deletes 12 test lines and adds 3
- **THEN** the tier is `medium` with the reason that the change removes tests

### Requirement: Review facts
The first review round SHALL count as approved only when the recorded round 1 of the current review returned `approve`. A head that differs from the reviewed head only by branch updates that the factory requested SHALL keep the review result. A pull request without a configured reviewer or without a readable review record SHALL NOT count as approved.

#### Scenario: Branch update by the factory
- **WHEN** round 1 approved a head and the factory then updated the branch from the base branch
- **THEN** the assessment of the new head still counts round 1 as approved

#### Scenario: No reviewer
- **WHEN** the configuration has no reviewer
- **THEN** no pull request is assessed as `low`

### Requirement: Undetermined facts
If the factory cannot determine the changed paths, the changed lines or the review history for the head, it SHALL assign no tier, SHALL report which fact is missing and SHALL leave the merge to a human. It SHALL NOT treat a missing fact as a passed rule.

#### Scenario: Line count fails
- **WHEN** the line count for the head fails or exceeds its limits
- **THEN** the assessment has no tier, names the missing line count, and the factory does not merge

### Requirement: Repository readiness
In `merge` mode the factory SHALL merge only while all of these hold: a reviewer is configured, the `repository` block declares at least one check, and GitHub reports at least one required status check for the base branch. At startup and whenever the result changes, the factory SHALL log each unmet requirement by name. While a requirement is unmet, the factory SHALL behave as in `report` mode.

#### Scenario: No required status check
- **WHEN** the mode is `merge` and the base branch has no required status check
- **THEN** the factory logs that requirement, assesses and reports, and merges nothing

#### Scenario: Rule cannot be read
- **WHEN** GitHub does not let the `gh` account read the rules of the base branch
- **THEN** the required status check counts as unmet and the log says that the rule is unreadable

### Requirement: Merge of a low-tier pull request
In `merge` mode with a ready repository, the factory SHALL merge a pull request whose current head is assessed as `low` once GitHub reports it as open, not a Draft, free of `needs-human-review` and `automation-stopped`, and mergeable with all branch rules satisfied. It SHALL read these facts fresh before the merge and SHALL merge only the assessed head with the configured `method`, which defaults to `squash`. It SHALL NOT bypass branch rules or enable GitHub auto-merge.

#### Scenario: Checks still running
- **WHEN** a `low` pull request waits and a required check is still running
- **THEN** the factory does not merge and checks again at the next regular read

#### Scenario: Head moved before the merge
- **WHEN** the head changes between the assessment and the merge
- **THEN** GitHub rejects the merge of the old head, and the factory assesses the new head

#### Scenario: Hold label
- **WHEN** a person adds `needs-human-review` to a `low` pull request
- **THEN** the factory does not merge it while the label is present

#### Scenario: Medium or high tier
- **WHEN** the tier is `medium` or `high`
- **THEN** the factory does not merge, and the pull request waits for a human as it does today

### Requirement: Refused merge
If GitHub refuses the merge, the factory SHALL read the pull request again. If the pull request is merged, the factory SHALL continue as after any merge. Otherwise it SHALL try again at later regular reads, up to three times for the same head, then post the refusal reason once and leave that head to a human.

#### Scenario: Rule requires an approval
- **WHEN** a ruleset requires an approving review that the pull request does not have
- **THEN** GitHub does not report the pull request as mergeable, the factory sends no merge, and the assessment comment says that the branch rules are not satisfied

#### Scenario: Three refusals
- **WHEN** GitHub refuses three merges of the same head
- **THEN** the factory posts the last reason once and sends no further merge for that head

### Requirement: Assessment on the pull request
For each assessed head the factory SHALL post one comment with the tier, every rule that applied, the counted lines, both limits, the assessed head and who merges. For `high` the comment SHALL say that the issue may need splitting into smaller issues. In `report` mode a `low` comment SHALL say that the factory would merge in `merge` mode. The factory SHALL NOT repeat the comment for the same head.

#### Scenario: Low tier in merge mode
- **WHEN** a pull request is assessed as `low` in `merge` mode with a ready repository
- **THEN** the comment names the tier, the counted lines and the head, and says that the factory merges after the required checks pass

#### Scenario: Restart
- **WHEN** the factory restarts while an assessed pull request waits
- **THEN** it posts no second comment for the same head

### Requirement: Assessment record
The store SHALL keep, for each assessed head, the tier or the missing fact, the rules that applied, the counted lines, the limits in force, the mode and the time. For each merged pull request it SHALL keep whether the factory or another party merged it. The records SHALL survive a restart and SHALL live outside the worktrees.

#### Scenario: Human merges a low-tier pull request in report mode
- **WHEN** a pull request is assessed as `low` in `report` mode and a person merges it
- **THEN** the record holds the tier `low` and a merge by another party

### Requirement: Assessment in the dashboard and statistics
The task page SHALL show the latest assessment of the pull request and who merged it. The statistics page SHALL show, for the selected period, the number of merged pull requests by tier and by merging party, and the number without an assessment. Pull requests from before this feature SHALL count as without an assessment.

#### Scenario: Period with both kinds of merge
- **WHEN** a period has four `low` pull requests merged by the factory, one `low` merged by a person and three `medium` merged by a person
- **THEN** the statistics page shows these three counts separately

#### Scenario: Earlier pull requests
- **WHEN** the period includes pull requests merged before the feature was installed
- **THEN** they appear as without an assessment and in no tier
