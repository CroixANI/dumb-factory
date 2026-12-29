## MODIFIED Requirements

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
