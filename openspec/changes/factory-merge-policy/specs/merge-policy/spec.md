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
In `report` and `merge` modes a worker SHALL assess an issue pull request when it makes the pull request Ready, and again when the head changes while that worker waits for the merge. An assessment SHALL apply to one head. The factory SHALL NOT assess archive pull requests and pull requests that `resume` makes Ready. A pull request that waits across a restart SHALL keep its last comment and SHALL get no new assessment until a worker makes it Ready again.

#### Scenario: New head
- **WHEN** a repair pushes a new head to an assessed pull request and the worker makes it Ready again
- **THEN** the earlier assessment no longer applies and the worker assesses the new head

#### Scenario: Archive pull request
- **WHEN** a Milestone archive pull request becomes Ready
- **THEN** the factory posts no assessment and a human merges it

#### Scenario: Resume
- **WHEN** `resume` makes a pull request Ready
- **THEN** the factory posts no assessment and a human merges it

### Requirement: Delivery in one run
A worker SHALL count a delivery as made in one run only when, in the same process and without a restart, it created the pull request itself, published exactly one head for it, passed every declared repository check on that head, and received exactly one review verdict, an `approve` for that head, and when the assessed head is that head. It SHALL use only what it observed itself. Every other case SHALL count as not made in one run.

#### Scenario: Push by a person after the review
- **WHEN** the worker published and reviewed head A, a person pushes head B, and the worker assesses B
- **THEN** the delivery of B is not made in one run

#### Scenario: Approved in the second round
- **WHEN** round 1 requested changes, the coder pushed a fix and round 2 approved
- **THEN** the delivery is not made in one run

#### Scenario: Pull request opened by the coder
- **WHEN** the host adopts a pull request that the coder opened
- **THEN** the delivery is not made in one run

#### Scenario: Repair after a restart
- **WHEN** a worker in a new process repairs a failed check of an earlier pull request and a new review cycle approves the repair in its round 1
- **THEN** the delivery is not made in one run

#### Scenario: Branch update
- **WHEN** the only review approved a head and the factory then updated the branch from the base branch
- **THEN** the delivery of the new head is not made in one run

#### Scenario: No reviewer
- **WHEN** the configuration has no reviewer
- **THEN** no delivery is made in one run

### Requirement: Other heads
A delivery SHALL NOT count as made in one run once the worker saw any other head on the pull request, also when the pull request returns to the first head.

#### Scenario: Head returns after a push by a person
- **WHEN** the worker published and reviewed head A, a person pushes head B and then restores head A
- **THEN** the delivery of A is not made in one run and the factory does not merge it

### Requirement: Repairs and inferred publication
A delivery SHALL NOT count as made in one run if the worker started any repair for the pull request, before or after publication and with or without a new head: a check repair, a conflict repair or a CI repair. It SHALL NOT count either if the worker did not confirm directly that its own request created the pull request and that its own push published the head. A repair that starts after an assessment SHALL end the right to merge that head.

#### Scenario: Check repair before publication
- **WHEN** a declared check fails before publication, the coder repairs it, and the worker then publishes one head that one review approves
- **THEN** the delivery is not made in one run

#### Scenario: CI repair without a new head
- **WHEN** a `low` head waits, a CI repair starts and ends without a commit
- **THEN** the factory does not merge that head

#### Scenario: Pull request found after a failed creation
- **WHEN** the request to create the pull request fails and the host then finds a matching open pull request
- **THEN** the delivery is not made in one run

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
A changed file SHALL be protected if its path or its old path matches a protected pattern. It SHALL be safe only if it is not protected and its path and its old path, if any, both match a safe pattern. A deleted file SHALL be classified by the path it had. A path that matches both lists SHALL be protected.

#### Scenario: Rename out of a protected folder
- **WHEN** a pull request moves `.github/workflows/ci.yml` to `ci/ci.yml`
- **THEN** the change touches a protected path

#### Scenario: Rename into a safe folder
- **WHEN** `safe_paths` holds `docs/**` and a pull request moves `internal/store/model.go` to `docs/model.go`
- **THEN** the file is not safe

### Requirement: Built-in protected paths
The factory SHALL treat these paths as protected in every repository, and no configuration SHALL remove them: everything under `.github/`, `.agents/`, `.claude/`, `.codex/` and `.dumb-factory/`, and the files `CODEOWNERS`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.gitattributes` and `.gitmodules` in any folder.

#### Scenario: Two-line workflow change
- **WHEN** a pull request changes two lines in `.github/workflows/ci.yml` and the delivery is made in one run
- **THEN** the tier is `medium` with the reason that the change touches a protected path

#### Scenario: Repository skill override
- **WHEN** a pull request changes `.dumb-factory/skills/review-pr.md`
- **THEN** the change touches a protected path

### Requirement: Protected skill files
The factory SHALL also treat as protected every skill file that it would select for a role under the loaded configuration, by the path that selects it and by the path of the file that this path resolves to through symbolic links.

#### Scenario: Configured skill path
- **WHEN** `reviewer.skill` is `tools/review.md` and a pull request changes that file
- **THEN** the change touches a protected path

#### Scenario: Skill behind a symbolic link
- **WHEN** `.agents/skills/review-pr/SKILL.md` is a symbolic link to `shared/review.md` and a pull request changes `shared/review.md`
- **THEN** the change touches a protected path

### Requirement: Tier rules
The assessment SHALL assign the highest tier that any rule gives and SHALL list every rule that applied. More counted lines than `large_change_lines` SHALL give `high`. If no rule for `high` or `medium` applies, the tier SHALL be `low`.

#### Scenario: Large change
- **WHEN** a pull request changes 620 lines, 30 of them under `.github/`
- **THEN** the tier is `high`, and the assessment lists the large change and the protected path

#### Scenario: Small change outside safe paths
- **WHEN** a pull request changes 8 lines in `internal/store/model.go`, the delivery is made in one run and no rule for `medium` applies
- **THEN** the tier is `low`

#### Scenario: Larger change inside safe paths
- **WHEN** `safe_paths` holds `docs/**`, a pull request changes 150 lines only in existing files under `docs/`, and the delivery is made in one run
- **THEN** the tier is `low`

### Requirement: Rules for the medium tier
Each of these SHALL give `medium`: a protected file; a symbolic link, a submodule or a binary file; a file that exists before and after the change with a different file mode; a deleted or renamed file that is not safe; more deleted than added test lines; a delivery that is not made in one run; and more counted lines than `small_change_lines` together with a file that is not safe.

#### Scenario: Ordinary change
- **WHEN** a pull request changes 150 lines in `internal/delivery/` and the delivery is made in one run
- **THEN** the tier is `medium` with the reason that the change is above the small limit outside safe paths

#### Scenario: Executable bit
- **WHEN** a pull request changes only the mode of `scripts/run` from `100644` to `100755`
- **THEN** the tier is `medium` with the reason that a file mode changed

#### Scenario: New file
- **WHEN** a pull request adds a 10-line regular file outside safe paths and no other rule applies
- **THEN** the added file alone gives no `medium`

#### Scenario: Safe deletion
- **WHEN** `safe_paths` holds `docs/**` and a pull request deletes `docs/old.md`
- **THEN** the deletion alone gives no `medium`

#### Scenario: Deletion outside safe paths
- **WHEN** a pull request deletes `internal/store/legacy.go`
- **THEN** the tier is `medium` with the reason that a file outside safe paths was deleted

#### Scenario: Test file renamed away
- **WHEN** a pull request renames `store_test.go` to `store_test.go.txt` and changes no line
- **THEN** the tier is `medium` with the reason that a file outside safe paths was renamed

#### Scenario: Tests removed
- **WHEN** a pull request of 15 lines deletes 12 test lines and adds 3
- **THEN** the tier is `medium` with the reason that the change removes tests

### Requirement: Undetermined facts
If the factory cannot determine the changed files or the changed lines for the head, it SHALL assign no tier, SHALL report which fact is missing and SHALL leave the merge to a human. It SHALL NOT treat a missing fact as a passed rule.

#### Scenario: File inventory fails
- **WHEN** the read of the changed files fails or exceeds its limits
- **THEN** the assessment has no tier, names the missing file inventory, and the factory does not merge

### Requirement: Repository readiness
In `merge` mode the repository SHALL be ready only while all readiness requirements hold. The local requirements are: a reviewer is configured; the `repository` block declares at least one check; `protected_paths` is not empty; and the configuration file lies outside the main checkout. While any requirement is unmet, the factory SHALL behave as in `report` mode.

#### Scenario: Configuration inside the main checkout
- **WHEN** the mode is `merge` and the configuration file lies in the main checkout
- **THEN** the factory logs that requirement, assesses and reports, and merges nothing

#### Scenario: No owner protected paths
- **WHEN** the mode is `merge` and `protected_paths` is empty
- **THEN** the factory logs that requirement and merges nothing

### Requirement: Report of unmet requirements
The factory SHALL log each unmet readiness requirement by name at startup and when the result changes. The readiness check SHALL run only after the existing startup validation, and the existing startup refusals SHALL stay in force.

#### Scenario: Requirement becomes unmet
- **WHEN** the last required status check is removed from the base branch while the factory runs
- **THEN** the factory logs that requirement once at the next read

#### Scenario: Configuration with commands inside a linked worktree
- **WHEN** the mode is `merge` and a configuration that declares repository commands lies in a linked worktree
- **THEN** the factory refuses to start as it does today

### Requirement: Readiness of the base branch
The readiness requirements SHALL also include that GitHub reports at least one required status check for the base branch and that the base branch requires no merge queue. The factory SHALL read both fresh before every merge. A read that fails or that the account may not perform SHALL count as unmet, and the log SHALL say so.

#### Scenario: No required status check
- **WHEN** the mode is `merge` and the base branch has no required status check
- **THEN** the factory logs that requirement, assesses and reports, and merges nothing

#### Scenario: Merge queue
- **WHEN** the base branch requires a merge queue
- **THEN** the factory logs that requirement and merges nothing

#### Scenario: Classic branch protection without admin access
- **WHEN** the required status checks are set in classic branch protection and the `gh` account may not read it
- **THEN** the requirement counts as unmet and the log says that the rules are unreadable

### Requirement: Who may merge
Only the worker that made the pull request Ready SHALL merge it, in the same process, in continuous mode, while it holds its slot and waits for the merge. After a restart, after a Ready handoff and in `resume` and `--once` runs the factory SHALL NOT merge. The factory SHALL send no merge after the first shutdown signal.

#### Scenario: Pull request handed off
- **WHEN** a `low` pull request left its slot through a bounded Ready handoff
- **THEN** the factory does not merge it and a human merges it

#### Scenario: Single batch
- **WHEN** a `--once` run makes a `low` pull request Ready in `merge` mode
- **THEN** the factory assesses and reports and does not merge

#### Scenario: Restart during the wait
- **WHEN** the factory restarts while a `low` pull request waits for its checks
- **THEN** the factory does not merge it, also when the pull request takes a slot again

### Requirement: Merge admission
Before a merge the factory SHALL read fresh from GitHub and require all of these: the repository is ready; the pull request is open, not a Draft, targets the base branch from the same repository and is the only open pull request that claims its issue; its head is the assessed `low` head; and its complete label list holds neither `needs-human-review` nor `automation-stopped`. An unknown or incomplete result SHALL prevent the merge.

#### Scenario: Hold label
- **WHEN** a person adds `needs-human-review` to a `low` pull request
- **THEN** the factory does not merge it while the label is present

#### Scenario: Required check removed
- **WHEN** the last required status check is removed from the base branch while a `low` pull request waits
- **THEN** the next admission finds the repository not ready and the factory sends no merge

#### Scenario: Medium or high tier
- **WHEN** the tier is `medium` or `high`, or the assessment has no tier
- **THEN** the factory does not merge, and the pull request waits for a human as it does today

### Requirement: Base branch moved
Before a merge the factory SHALL read the head of the base branch. If it differs from the merge base of the assessment, the factory SHALL compute the result of merging the assessed head into that base head, read the changed files between the base head and the result, and apply the tier rules to them. It SHALL merge only if the tier is still `low`. If it cannot compute the result or read its files, it SHALL NOT merge.

#### Scenario: File renamed into a protected folder on the base branch
- **WHEN** a `low` head changes two lines in `tools/check.yml`, and the base branch then moves that file to `.github/workflows/check.yml`
- **THEN** the merge result touches a protected path and the factory does not merge

#### Scenario: Unrelated change on the base branch
- **WHEN** the base branch gains a commit that touches none of the files of a `low` head
- **THEN** the merge result gives the same tier and the factory may merge

#### Scenario: Result cannot be computed
- **WHEN** the base branch moved and the factory cannot compute the merge result
- **THEN** the factory does not merge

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
A confirmed response SHALL mark the merge as made by the factory. If the response does not arrive, the factory SHALL send no second request for that head, and a pull request later found merged at that head SHALL have an unknown merging party. After three rejected requests for the same head the factory SHALL post the last reason once and leave that head to a human.

#### Scenario: Lost response
- **WHEN** the factory sends a merge, the response does not arrive, and the next read shows the pull request as merged at the requested head
- **THEN** the record holds an unknown merging party and the factory continues as after any merge

#### Scenario: Lost response and another head merged
- **WHEN** the response to a merge of head A does not arrive and a person later pushes and merges head B
- **THEN** the record holds a merge by another party

#### Scenario: Three rejections
- **WHEN** GitHub rejects three merges of the same head
- **THEN** the factory posts the last reason once and sends no further merge for that head

### Requirement: Assessment on the pull request
For each assessed head the worker SHALL post one comment with the tier or the missing fact, every rule that applied, the counted lines, both limits, the assessed head and who merges. For `high` the comment SHALL say that the issue may need splitting.

#### Scenario: High tier
- **WHEN** a pull request is assessed as `high`
- **THEN** the comment names the tier, the rules, the counted lines and the head, says that a human merges and that the issue may need splitting

### Requirement: Who merges in the comment
The comment SHALL say that the factory merges only for a `low` head in `merge` mode with a ready repository in continuous mode. It SHALL then name the conditions: the worker still waits in its slot, no hold label is present, and GitHub reports the pull request as ready to merge. In every other case it SHALL say that a human merges.

#### Scenario: Low tier in merge mode
- **WHEN** a pull request is assessed as `low` in `merge` mode with a ready repository
- **THEN** the comment names the conditions under which the factory merges

#### Scenario: Low tier in a single batch
- **WHEN** a `--once` run assesses a pull request as `low` in `merge` mode
- **THEN** the comment says that a human merges

#### Scenario: Low tier while the repository is not ready
- **WHEN** a pull request is assessed as `low` in `merge` mode and the base branch has no required status check
- **THEN** the comment says that a human merges and names the unmet requirement

### Requirement: Comment before the merge
The factory SHALL merge a head only if the posted assessment comment for that head says that the factory merges. A head whose comment says that a human merges, or whose comment could not be posted, SHALL stay with a human until the head changes.

#### Scenario: Comment fails
- **WHEN** the comment for a `low` head cannot be posted
- **THEN** the factory does not merge that head

#### Scenario: Repository becomes ready after the comment
- **WHEN** the rules of the base branch are unreadable at the Ready transition, the comment for a `low` head says that a human merges, and a later read finds the repository ready
- **THEN** the factory does not merge that head

### Requirement: Assessment record
The store SHALL keep, for each assessment, the head, the tier or the missing fact, the rules that applied, the counted lines, the limits in force, the mode and the time. For each merged pull request it SHALL keep the merged head and whether the factory or another party merged it. Without a recorded factory merge the merging party SHALL be another party, or unknown after a lost response for the merged head. The record SHALL serve the dashboard and the statistics and SHALL NOT decide a merge.

#### Scenario: Human merges a low-tier pull request in report mode
- **WHEN** a pull request is assessed as `low` in `report` mode and a person merges it
- **THEN** the record holds the tier `low` and a merge by another party

### Requirement: Assessment in the dashboard and statistics
The task page SHALL show the latest assessment of the pull request and who merged it. The statistics page SHALL show, for the selected period, the number of merged pull requests by tier and by merging party, with the tier of the merged head, and the number without an assessment. Pull requests from before this feature SHALL count as without an assessment.

#### Scenario: Period with both kinds of merge
- **WHEN** a period has four `low` pull requests merged by the factory, one `low` merged by a person and three `medium` merged by a person
- **THEN** the statistics page shows these three counts separately

#### Scenario: Merged head differs from the assessed head
- **WHEN** a person pushes to an assessed pull request and merges before the factory assesses the new head
- **THEN** the pull request counts as without an assessment
