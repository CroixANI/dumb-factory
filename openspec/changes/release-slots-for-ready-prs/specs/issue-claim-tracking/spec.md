# Spec Delta

## ADDED Requirements

### Requirement: Preserve claims during Ready handoff
In the opt-in continuous mode the factory SHALL transfer only a verified open Ready issue PR to one background monitor. It SHALL retain the issue claim across handoff, monitoring and repair. It SHALL apply the original dispatch reopen count to merge suppression and retain existing failure cooldowns on closure without merge.

#### Scenario: Ready with or without automated review
- **WHEN** configured review has approved the current head or no reviewer is configured, and the expected repository, main base, branch, head, Ready status and absence of holds are confirmed
- **THEN** a monitor can take ownership without marking the issue merged or completing its run

#### Scenario: Stale listing and delayed issue closure
- **WHEN** a listing omits a monitored PR or its issue still appears open after observed merge
- **THEN** the local claim prevents duplicate work before merge and a verified new reopen is required after merge

#### Scenario: Closure without merge
- **WHEN** the monitor confirms closure without merge
- **THEN** the run fails once, the reservation is released and normal issue cooldown and eligibility checks apply

### Requirement: Admit repairs through the worker pool
Background monitoring SHALL use read-only observations, existing backoff and exclusive ownership. A confirmed conflict or eligible failed GitHub Actions check SHALL enqueue at most one repair per PR, with priority over new issues at the next available slot and subject to provider admission. Repair SHALL retain the existing budget and publication safeguards.

#### Scenario: Conflict while all slots are busy
- **WHEN** repeated polls confirm the same conflict at the PR limit
- **THEN** one repair waits without a worktree and can use the next available slot without a new PR reservation

#### Scenario: Failed CI after slot reuse
- **WHEN** a monitored PR has a failed check while its former slot is busy
- **THEN** the watcher SHALL queue recovery without writing to GitHub or starting a coder
- **AND** the worker SHALL revalidate ownership, approval, holds, checkout, head and failed run attempt before acting

#### Scenario: Conflict and CI failure overlap
- **WHEN** both signals apply to one PR
- **THEN** a single worker SHALL resolve the conflict first and discard stale CI evidence after a head change

#### Scenario: CI recovery across restart
- **WHEN** a watcher rediscovers a failed run after a push or restart
- **THEN** recovery SHALL preserve reserved attempts, avoid duplicate reruns and enforce three attempts per PR across coder calls and reruns independently of conflict and review budgets

#### Scenario: Head or hold changes before repair
- **WHEN** a queued repair encounters an external head, uncertain ownership, a hold or exhausted budget
- **THEN** the host applies existing stop and escalation rules without changing the branch or removing holds

#### Scenario: Repair returns to monitoring
- **WHEN** an authorized repair pushes a verified resolution on the same branch
- **THEN** configured review repeats on the new head before Ready and only one monitor resumes with the remaining budget

#### Scenario: Cancellation and restart
- **WHEN** shutdown occurs with waiting or queued work
- **THEN** monitors stop, pending work starts no new coder and active workers drain before repository ownership is released
- **AND** restart rebuilds claims from complete open PR discovery before new dispatch and resumes automation only for verified eligible factory PRs
