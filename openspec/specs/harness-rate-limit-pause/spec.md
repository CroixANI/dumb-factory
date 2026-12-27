# harness-rate-limit-pause Specification

## Purpose

Prevent repeated quota failures while preserving progress and the user's choice of provider.

## Design rationale

The binary embeds IANA time zone data so named reset times also work on machines without a zoneinfo database. An elapsed countdown only makes a retry eligible. The dashboard waits for a new factory snapshot before announcing recovery, since the next provider call may extend the pause.

## Requirements

### Requirement: Reliable quota detection
The factory SHALL distinguish verified quota failures from authentication, permissions, timeouts, ordinary errors and successful model output.

#### Scenario: Claude reports a reset after midnight
- **WHEN** a failed Claude response at 21:37 on December 16 reports `You've hit your 5-hour limit · resets 12:20am (Europe/Warsaw)`
- **THEN** the next attempt is scheduled no earlier than December 17 at 00:20 in Europe/Warsaw even if the envelope subtype is success

#### Scenario: Quoted errors in a successful response
- **WHEN** a model discusses a rate limit in successful output or a GitHub API call is throttled
- **THEN** the factory does not suspend the harness on that evidence

#### Scenario: Several Claude results
- **WHEN** one Claude invocation returns several terminal results
- **THEN** the latest failed result establishes whether this is a quota failure, even if a later result is successful
- **AND** a limit event seen before a successful result with at least one turn is not evidence for a later failure, while an empty result with no turns leaves that evidence in place

#### Scenario: Unknown reset time
- **WHEN** a verified quota error lacks a reliable future reset time
- **THEN** the factory retries with exponential delays starting at five minutes and capped at one hour until recovery or cancellation

### Requirement: Shared cancellable pause
The factory SHALL suspend new invocations of a limited provider across all slots and roles in the process without switching providers.

#### Scenario: Simultaneous failures and wake-up
- **WHEN** two slots report limits on the same provider
- **THEN** both respect the later valid deadline and exactly one waiting operation tests recovery at expiry
- **AND** another quota failure extends the pause while success releases waiting work on the original provider

#### Scenario: Other work continues
- **WHEN** a provider is paused
- **THEN** unrelated active commands, eligible calls to other providers and PR merge monitoring continue, while an otherwise idle scheduler sleeps until an actionable deadline, completion or cancellation

#### Scenario: Archive interrupted
- **WHEN** the archive coder reaches quota
- **THEN** the milestone stays open and the host rechecks eligibility and existing archive PRs before resuming in the retained worktree

#### Scenario: Shutdown during sleep
- **WHEN** SIGINT or SIGTERM arrives during a pause
- **THEN** blocked waits terminate promptly and normal shutdown cleanup runs without a new harness call

### Requirement: Operator visibility
The factory SHALL emit structured pause, deadline change, retry and recovery events without raw CLI output or prompts.

#### Scenario: Shared pause in two slots
- **WHEN** both slots observe the same quota window
- **THEN** the operator sees one pause transition with provider, affected role and next attempt time, followed by a recovery event after successful resumption

#### Scenario: Deadline changes and recovery probes
- **WHEN** the coordinator extends a pause, admits a probe or observes recovery
- **THEN** it emits one event per transition with the UTC observation time, provider, role, reason category and applicable next attempt and reset timestamps
- **AND** unavailable telemetry cannot delay a probe or change scheduling

### Requirement: Conflict repair across a provider pause
In continuous mode the factory SHALL preserve interrupted issue and archive conflict repairs across a quota pause, including work begun during idle reconciliation.

#### Scenario: Safe continuation
- **WHEN** quota interrupts a repair with a merge in progress
- **THEN** retain the worktree, partial edits and remaining repair budget, revalidate ownership and eligibility and continue on the configured provider without repeating completed host actions
- **AND** recheck mergeability against refreshed main before publishing

#### Scenario: State changes while paused
- **WHEN** the PR closes, merges or acquires an unexpected head during the pause
- **THEN** stop the repair without pushing, requesting human attention for an unexpected head
