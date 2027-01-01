# Spec Delta

## Purpose

Decides which Ready factory pull requests the factory merges itself and which wait for a human, from recorded facts about the change and the repository.

## ADDED Requirements

### Requirement: Merge policy modes
The configuration SHALL accept an optional `merge_policy` block with a `mode` of `off`, `report` or `merge`. A missing block or mode SHALL mean `off`. In `off` the factory SHALL assess nothing and merge nothing. In `report` it SHALL assess and report but never merge. In `merge` it SHALL also merge as the other requirements allow. `method` SHALL be `squash`, `merge` or `rebase` and SHALL default to `squash`. An unknown mode, method or field value SHALL fail configuration loading.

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
In `report` and `merge` modes the factory SHALL assess an issue pull request that the host created, when the host makes it Ready, and again when its head or the loaded policy changes while a worker holds a slot for it. An assessment SHALL apply to one head under one policy. The factory SHALL NOT assess archive pull requests, pull requests that a coder or a person opened, and pull requests continued with `resume`.

#### Scenario: New head
- **WHEN** a repair pushes a new head to an assessed pull request
- **THEN** the earlier assessment no longer applies and the factory assesses the new head

#### Scenario: Policy changed across a restart
- **WHEN** the factory restarts with a longer `protected_paths` list while an assessed pull request waits with the same head
- **THEN** the earlier assessment no longer applies and the factory assesses the head under the new policy

#### Scenario: Archive pull request
- **WHEN** a Milestone archive pull request becomes Ready
- **THEN** the factory posts no assessment and a human merges it

#### Scenario: Pull request opened by the coder
- **WHEN** the host adopts a pull request that the coder opened
- **THEN** the factory posts no assessment and a human merges it

### Requirement: Delivery evidence
In `report` and `merge` modes the factory SHALL keep a durable record for each issue pull request that the host creates. The record SHALL hold the repository, the pull request, the issue, the branch, every head that the host published or accepted for it, and every review verdict with its head. It SHALL cover repairs, new review cycles and restarts, and SHALL live outside the worktrees. The assessment SHALL read the review history and the published heads only from this record.

#### Scenario: Review record retired at Ready
- **WHEN** the review checkpoint of a pull request is retired after the Ready transition
- **THEN** the delivery evidence still holds its verdicts and heads

#### Scenario: Record cannot be written
- **WHEN** a write to the delivery evidence fails
- **THEN** the evidence counts as incomplete for that pull request from then on

#### Scenario: Pull request from before the feature
- **WHEN** a pull request was created before the mode left `off`
- **THEN** it has no delivery evidence

### Requirement: Changed files and lines
The assessment SHALL read, between the merge base with the base branch and the assessed head, every changed file with its status, its old path if renamed, its old and new file mode, and whether it is binary or a submodule. It SHALL count the added and deleted lines of all changed files, with no category left out. `small_change_lines` SHALL default to 20 and `large_change_lines` to 400. Both SHALL be positive integers, and the small limit SHALL be lower than the large limit.

#### Scenario: Documentation counts
- **WHEN** a pull request changes 300 lines under `docs/` and 12 lines of Go code
- **THEN** the assessment counts 312 lines

#### Scenario: Limits in the wrong order
- **WHEN** `small_change_lines` is 500 and `large_change_lines` is 400
- **THEN** the factory refuses to start and names both fields

### Requirement: Path lists
The block SHALL accept `safe_paths` and `protected_paths` as lists of patterns relative to the repository root, with `/` as the separator. `*` SHALL match within one segment and `**`, as a whole segment, any number of segments. A pattern without a slash SHALL match a file name in any folder. Protected patterns SHALL match without regard to letter case, and safe patterns with regard to it.

#### Scenario: Safe pattern that covers a protected file
- **WHEN** `safe_paths` holds `*.md` and the pull request changes `docs/guide.md` and `AGENTS.md`
- **THEN** `docs/guide.md` is safe and `AGENTS.md` is protected

#### Scenario: Letter case
- **WHEN** a pull request adds `.GitHub/workflows/extra.yml`
- **THEN** the change touches a protected path

### Requirement: Invalid patterns
An empty pattern, a leading slash, a backslash, a `..` segment and `**` inside a segment SHALL fail configuration loading with the name of the field and the pattern.

#### Scenario: Leading slash
- **WHEN** `safe_paths` holds `/docs/**`
- **THEN** the factory refuses to start and names the field and the pattern

#### Scenario: Double star inside a segment
- **WHEN** `protected_paths` holds `internal/**.go`
- **THEN** the factory refuses to start and names the field and the pattern

### Requirement: Classification of a changed file
A changed file SHALL be protected if its path or its old path matches a protected pattern. It SHALL be safe only if it is not protected and its path and its old path, if any, both match a safe pattern. A path that matches both lists SHALL be protected.

#### Scenario: Rename out of a protected folder
- **WHEN** a pull request moves `.github/workflows/ci.yml` to `ci/ci.yml`
- **THEN** the change touches a protected path

#### Scenario: Rename into a safe folder
- **WHEN** `safe_paths` holds `docs/**` and a pull request moves `internal/store/model.go` to `docs/model.go`
- **THEN** the file is not safe

### Requirement: Built-in protected paths
The factory SHALL treat these paths as protected in every repository, and no configuration SHALL remove them: everything under `.github/`, `.agents/`, `.claude/`, `.codex/` and `.dumb-factory/`, the files `CODEOWNERS`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.gitattributes` and `.gitmodules` in any folder, and every skill file that the loaded configuration names.

#### Scenario: Two-line workflow change
- **WHEN** a pull request changes two lines in `.github/workflows/ci.yml` and its only review verdict is an approval
- **THEN** the tier is `medium` with the reason that the change touches a protected path

#### Scenario: Configured skill path
- **WHEN** `reviewer.skill` is `tools/review.md` and a pull request changes that file
- **THEN** the change touches a protected path

### Requirement: Tier rules
The assessment SHALL assign the highest tier that any rule gives and SHALL list every rule that applied. More counted lines than `large_change_lines` SHALL give `high`. If no rule for `high` or `medium` applies, the tier SHALL be `low`.

#### Scenario: Large change
- **WHEN** a pull request changes 620 lines, 30 of them under `.github/`
- **THEN** the tier is `high`, and the assessment lists the large change and the protected path

#### Scenario: Small change outside safe paths
- **WHEN** a pull request changes 8 lines in `internal/store/model.go`, its only published head has one review verdict, an approval, and no rule for `medium` applies
- **THEN** the tier is `low`

#### Scenario: Larger change inside safe paths
- **WHEN** `safe_paths` holds `docs/**`, a pull request changes 150 lines only in existing files under `docs/`, and its only published head has one review verdict, an approval
- **THEN** the tier is `low`

### Requirement: Rules for the medium tier
Each of these SHALL give `medium`: a protected file; a symbolic link, a submodule, a binary file or a changed file mode; a deleted or renamed file that is not safe; more deleted than added test lines; review facts that are not clean; and more counted lines than `small_change_lines` together with a file that is not safe.

#### Scenario: Ordinary change
- **WHEN** a pull request changes 150 lines in `internal/delivery/` and its review facts are clean
- **THEN** the tier is `medium` with the reason that the change is above the small limit outside safe paths

#### Scenario: Executable bit
- **WHEN** a pull request changes only the mode of `scripts/run` from `100644` to `100755`
- **THEN** the tier is `medium` with the reason that a file mode changed

#### Scenario: Test file renamed away
- **WHEN** a pull request renames `store_test.go` to `store_test.go.txt` and changes no line
- **THEN** the tier is `medium` with the reason that a file outside safe paths was renamed

#### Scenario: Tests removed
- **WHEN** a pull request of 15 lines deletes 12 test lines and adds 3
- **THEN** the tier is `medium` with the reason that the change removes tests

### Requirement: Clean review facts
The review facts SHALL be clean only when the delivery evidence is complete, holds exactly one head for the pull request, that head is the assessed head, and the only review verdict in the record is an `approve` for that head. Every other head SHALL make them not clean, including a branch update, a repair and a push by a person. A pull request without a configured reviewer SHALL NOT have clean review facts.

#### Scenario: Approved in the second round
- **WHEN** round 1 requested changes, the coder pushed a fix and round 2 approved
- **THEN** the review facts are not clean

#### Scenario: New review cycle after a CI repair
- **WHEN** the first review approved, a CI repair pushed a new head, and a new review cycle approved that head in its round 1
- **THEN** the review facts are not clean, because the record holds two heads and two verdicts

#### Scenario: Branch update
- **WHEN** the only review approved a head and the factory then updated the branch from the base branch
- **THEN** the review facts of the new head are not clean

### Requirement: Undetermined facts
If the factory cannot determine the changed files, the changed lines or the delivery evidence for the head, it SHALL assign no tier, SHALL report which fact is missing and SHALL leave the merge to a human. It SHALL NOT treat a missing fact as a passed rule. A fact that is known and fails a rule SHALL give a tier as that rule states.

#### Scenario: File inventory fails
- **WHEN** the read of the changed files fails or exceeds its limits
- **THEN** the assessment has no tier, names the missing file inventory, and the factory does not merge

#### Scenario: No delivery evidence
- **WHEN** a pull request has no delivery evidence or the evidence is incomplete
- **THEN** the assessment has no tier and names the missing delivery evidence

### Requirement: Repository readiness
In `merge` mode the repository SHALL be ready only while all readiness requirements hold. The local requirements are: a reviewer is configured; the `repository` block declares at least one check; `protected_paths` is not empty; and the configuration file lies outside the main checkout and every worktree of the repository. The factory SHALL log each unmet requirement by name at startup and when the result changes, and SHALL behave as in `report` mode while any is unmet.

#### Scenario: Configuration inside the main checkout
- **WHEN** the mode is `merge` and the configuration file lies in the main checkout
- **THEN** the factory logs that requirement, assesses and reports, and merges nothing

#### Scenario: No owner protected paths
- **WHEN** the mode is `merge` and `protected_paths` is empty
- **THEN** the factory logs that requirement and merges nothing

### Requirement: Readiness of the base branch
The readiness requirements SHALL also include that GitHub reports at least one required status check for the base branch and that the base branch requires no merge queue. The factory SHALL read both fresh before every merge.

#### Scenario: No required status check
- **WHEN** the mode is `merge` and the base branch has no required status check
- **THEN** the factory logs that requirement, assesses and reports, and merges nothing

#### Scenario: Merge queue
- **WHEN** the base branch requires a merge queue
- **THEN** the factory logs that requirement and merges nothing

#### Scenario: Rule cannot be read
- **WHEN** GitHub does not let the `gh` account read the rules of the base branch
- **THEN** the requirements that depend on the rules count as unmet and the log says that the rules are unreadable

### Requirement: Who may merge
Only a worker that holds a slot for the pull request in continuous mode SHALL merge it, including after a restart. Background monitoring after a Ready handoff, idle reconciliation, `resume` and `--once` runs SHALL NOT merge. The factory SHALL send no merge after the first shutdown signal.

#### Scenario: Pull request handed off
- **WHEN** a `low` pull request left its slot through a bounded Ready handoff
- **THEN** the factory does not merge it and a human merges it

#### Scenario: Single batch
- **WHEN** a `--once` run makes a `low` pull request Ready in `merge` mode
- **THEN** the factory assesses and reports and does not merge

#### Scenario: Restart with a slot
- **WHEN** the factory restarts, a worker takes a slot for a waiting pull request, and the delivery evidence and the assessed head still match GitHub
- **THEN** that worker may merge the pull request

### Requirement: Merge admission
Before a merge the factory SHALL read fresh from GitHub and require all of these: the repository is ready; the pull request is open, not a Draft, targets the base branch from the same repository and is the only open pull request that claims its issue; its head is the assessed `low` head under the loaded policy; and its complete label list holds neither `needs-human-review` nor `automation-stopped`. An unknown or incomplete result SHALL prevent the merge.

#### Scenario: Hold label
- **WHEN** a person adds `needs-human-review` to a `low` pull request
- **THEN** the factory does not merge it while the label is present

#### Scenario: Required check removed
- **WHEN** the last required status check is removed from the base branch while a `low` pull request waits
- **THEN** the next admission finds the repository not ready and the factory sends no merge

#### Scenario: Medium or high tier
- **WHEN** the tier is `medium` or `high`, or the assessment has no tier
- **THEN** the factory does not merge, and the pull request waits for a human as it does today

### Requirement: Merge state
The factory SHALL merge only when the fresh read reports the merge state `CLEAN` for the pull request. Every other state, and a state that GitHub has not computed yet, SHALL prevent the merge.

#### Scenario: Checks still running
- **WHEN** a `low` pull request waits and a required check is still running
- **THEN** the merge state is not `CLEAN`, and the factory checks again at the next regular read

#### Scenario: Rule requires an approval
- **WHEN** a ruleset requires an approving review that the pull request does not have
- **THEN** the merge state is not `CLEAN` and the factory sends no merge

### Requirement: Merge operation
The factory SHALL merge with one direct request that names the assessed head and the configured method, and that GitHub either completes at once or rejects. It SHALL NOT enable GitHub auto-merge, add the pull request to a merge queue or bypass branch rules.

#### Scenario: Head moved before the merge
- **WHEN** the head changes between the admission and the merge
- **THEN** GitHub rejects the request for the old head, and the factory assesses the new head

### Requirement: Merge attempts
The factory SHALL record each merge attempt durably before it sends the request, and the result after it. A confirmed response SHALL mark the merge as made by the factory. If the response is lost and the pull request is later found merged, the merging party SHALL be unknown. After three rejected requests for the same head the factory SHALL post the last reason once and leave that head to a human. The count SHALL survive a restart.

#### Scenario: Lost response
- **WHEN** the factory sends a merge, the response does not arrive, and the next read shows the pull request as merged
- **THEN** the record holds an unknown merging party and the factory continues as after any merge

#### Scenario: Three rejections across a restart
- **WHEN** GitHub rejects two merges of a head, the factory restarts, and GitHub rejects a third
- **THEN** the factory posts the last reason once and sends no further merge for that head

### Requirement: Assessment on the pull request
For each assessment the factory SHALL post one comment with the tier or the missing fact, every rule that applied, the counted lines, both limits, the assessed head and who merges. For `high` the comment SHALL say that the issue may need splitting. In `report` mode, or while the repository is not ready, a `low` comment SHALL say that a human merges.

#### Scenario: Low tier in merge mode
- **WHEN** a pull request is assessed as `low` in `merge` mode with a ready repository
- **THEN** the comment names the tier, the counted lines and the head, and says that the factory merges after GitHub reports the pull request as ready to merge

### Requirement: One comment per assessment
The factory SHALL NOT repeat a comment for an unchanged assessment. A comment for a new assessment of the same pull request SHALL say that it replaces the earlier one.

#### Scenario: Restart without a change
- **WHEN** the factory restarts with the same policy while an assessed pull request waits with the same head
- **THEN** it posts no second comment

#### Scenario: Rollback to report mode
- **WHEN** the factory restarts in `report` mode while a pull request has a `low` comment from `merge` mode
- **THEN** it posts a new comment that replaces the earlier one and says that a human merges

### Requirement: Assessment record
The factory SHALL keep durably, for each assessment, the head, the tier or the missing fact, the rules that applied, the counted lines, the limits and path lists in force, the mode and the time. For each merged pull request it SHALL keep the merged head and whether the factory, another party or an unknown party merged it. The factory SHALL NOT merge a head whose assessment it could not record.

#### Scenario: Human merges a low-tier pull request in report mode
- **WHEN** a pull request is assessed as `low` in `report` mode and a person merges it
- **THEN** the record holds the tier `low` and a merge by another party

#### Scenario: Record cannot be written
- **WHEN** the write of a `low` assessment fails
- **THEN** the factory does not merge that head

### Requirement: Assessment in the dashboard and statistics
The task page SHALL show the latest assessment of the pull request and who merged it. The statistics page SHALL show, for the selected period, the number of merged pull requests by tier and by merging party, with the tier of the merged head, and the number without an assessment. Pull requests from before this feature SHALL count as without an assessment.

#### Scenario: Period with both kinds of merge
- **WHEN** a period has four `low` pull requests merged by the factory, one `low` merged by a person and three `medium` merged by a person
- **THEN** the statistics page shows these three counts separately

#### Scenario: Merged head differs from the assessed head
- **WHEN** a person pushes to an assessed pull request and merges before the factory assesses the new head
- **THEN** the pull request counts as without an assessment
