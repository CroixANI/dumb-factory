# Spec Delta

## ADDED Requirements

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
