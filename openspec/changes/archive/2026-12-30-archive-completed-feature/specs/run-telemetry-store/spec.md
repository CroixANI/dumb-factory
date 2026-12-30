# Spec Delta

## MODIFIED Requirements

### Requirement: Durable task and step outcomes
The store SHALL keep one outcome per repository, target and work cycle and one per logical stage occurrence. Identify issue targets by issue number and archive targets by kind and milestone or Feature number, or a unique PR binding to that target. Change names are mutable metadata. The writer SHALL preserve cycle identity through retries, resume, restarts and Ready handoffs.

#### Scenario: Recover an archive before any worker starts
- **WHEN** 26 runs fail before recording steps and the archive PR merges on the next run
- **THEN** the store reports one successful task, zero failed tasks and 27 runs without inventing steps

#### Scenario: Update an outcome
- **WHEN** an escalated cycle resumes, runs and its PR merges, then receives a stale failure or repeated success
- **THEN** its single outcome moves from escalated to running to succeeded and stays succeeded

#### Scenario: Archive recovery
- **WHEN** a quota pause changes the referenced set, restart reuses the PR with no change list and conflict repair supplies only PR and branch
- **THEN** all executions retain the original repository and milestone cycle, including costs, even if the change set is empty

#### Scenario: Confirm a Feature archive merge after command exit
- **WHEN** an explicit Feature archive leaves an open PR and later read-only reconciliation verifies its merge
- **THEN** the store marks the same Feature archive cycle succeeded without recording a milestone or launching a repair

### Requirement: Rebuild legacy groups
Within a repository the store SHALL use issue number or unique archive evidence from PR URL, an exact milestone or Feature archive branch, or a scoped milestone or Feature number. The store SHALL keep the archive target kinds separate when their numbers match. It SHALL use milestone title and canonical change set only as a fallback, mark inferred groups and isolate ambiguous runs without rewriting history.

#### Scenario: Shared legacy archive branch
- **WHEN** two legacy archive PR URLs differ but share a milestone branch
- **THEN** each PR retains a separate cycle and branch-only records with multiple candidates stay isolated

#### Scenario: Legacy repair
- **WHEN** an archive repair without changes matches one archive by PR or exact branch
- **THEN** both runs share the inferred cycle and a successful repair alone cannot complete it

#### Scenario: Legacy completion
- **WHEN** historical evidence confirms merge for one cycle, Ready on an open PR for another and only generic run success for a third
- **THEN** their outcomes are succeeded, waiting and unknown respectively until stronger evidence arrives

#### Scenario: Unidentified targets
- **WHEN** two legacy archive runs lack reliable PR, branch and milestone identity
- **THEN** the runs remain separate after restart
