# Spec Delta

## ADDED Requirements

### Requirement: One early attempt after a model change
When an accepted change gives a role another explicit model of the same paused provider, the factory SHALL permit one eligible attempt of that role with that model before the deadline. It SHALL start no synthetic call and SHALL run at most one probe of a provider at a time across slots and roles. Attempts with other models SHALL keep waiting.

#### Scenario: Competing slots
- **WHEN** two reviews wait for the same provider and the operator selects another model for the reviewer
- **THEN** exactly one of them starts before the deadline and the other waits for its result

#### Scenario: Early attempt succeeds
- **WHEN** the early attempt succeeds
- **THEN** further attempts with that model can start during the pause, while the pause and its deadline stay for other models

#### Scenario: Early attempt reaches a quota
- **WHEN** the early attempt fails with a quota error
- **THEN** the pause and its deadline stay, and that model waits for the later of this deadline and its own reported reset

#### Scenario: Attempt does not reach the provider
- **WHEN** an authorization check, a shutdown or a newer change stops the attempt before the provider call
- **THEN** the early attempt is not used up, unless the newer change replaced its model

#### Scenario: Only other settings change before launch
- **WHEN** the operator selects another model during a pause and then changes only effort, binary or transport before the early attempt starts
- **THEN** the one early attempt for that model remains and uses the latest settings
- **AND** the later change adds no second early attempt, also when the first was already used

#### Scenario: No early attempt
- **WHEN** a request repeats the current model, changes only other settings, selects the CLI default, moves the role to a provider that is already paused or selects a model that already reached the quota in this pause
- **THEN** the request creates no early attempt, and work without an earlier unused one keeps the ordinary deadline

#### Scenario: Another name of an exhausted model
- **WHEN** an ACP session reports that the selected name resolves to a model that already reached the quota in this pause
- **THEN** the factory sends no prompt, and attempts with that name wait like attempts with the exhausted model

#### Scenario: Deadline passes at the same time
- **WHEN** the deadline passes while an early attempt is still unused
- **THEN** one ordinary recovery probe runs and the early attempt expires

#### Scenario: Late result of the former model
- **WHEN** an attempt that started before the change ends with a quota error or succeeds
- **THEN** its result counts for its own model and neither uses up nor replaces the early attempt

## MODIFIED Requirements

### Requirement: Shared cancellable pause
The factory SHALL suspend new invocations of a limited provider across all slots and roles in the process. It SHALL NOT switch providers by itself. An operator's [live change](../live-agent-settings/spec.md) SHALL take effect during a pause without clearing the pause of the former provider.

#### Scenario: Simultaneous failures and wake-up
- **WHEN** two slots report limits on the same provider
- **THEN** both respect the later valid deadline and exactly one waiting operation tests recovery at expiry
- **AND** another quota failure extends the pause while success of that recovery attempt releases work that still waits for this provider

#### Scenario: Other work continues
- **WHEN** a provider is paused
- **THEN** unrelated active commands, eligible calls to other providers and PR merge monitoring continue, while an otherwise idle scheduler sleeps until an actionable deadline, completion or cancellation

#### Scenario: Archive interrupted
- **WHEN** the archive coder reaches quota
- **THEN** the milestone stays open and the host rechecks eligibility and existing archive PRs before resuming in the retained worktree

#### Scenario: Shutdown during sleep
- **WHEN** SIGINT or SIGTERM arrives during a pause
- **THEN** blocked waits terminate promptly and normal shutdown cleanup runs without a new harness call

#### Scenario: Switch to an available provider
- **WHEN** the operator switches a role from a paused provider to an available one
- **THEN** waiting work of that role and the scheduler wake at once and use the new provider, subject to the rules for [safe continuation and partial edits](../live-agent-settings/spec.md)
- **AND** the former provider stays paused until its own recovery, and nothing switches back automatically

### Requirement: Conflict repair across a provider pause
In continuous mode the factory SHALL preserve interrupted issue and archive conflict repairs across a quota pause, including work begun during idle reconciliation.

#### Scenario: Safe continuation
- **WHEN** quota interrupts a repair with a merge in progress
- **THEN** retain the worktree, partial edits and remaining repair budget, revalidate ownership and eligibility and continue with the current coder settings without repeating completed host actions
- **AND** recheck mergeability against refreshed main before publishing

#### Scenario: State changes while paused
- **WHEN** the PR closes, merges or acquires an unexpected head during the pause
- **THEN** stop the repair without pushing, requesting human attention for an unexpected head
