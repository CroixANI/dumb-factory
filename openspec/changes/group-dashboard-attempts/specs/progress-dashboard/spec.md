## ADDED Requirements

### Requirement: Grouped task history
Live HTML, offline reports and the status API SHALL share task outcomes, secondary physical run totals and recent completed cycles grouped before truncation. Both views SHALL present one expandable row per cycle with a run count only for multiple runs, summed usage and available PR links. Details SHALL expose ordered run and step attempts with status, timing, provider, usage and available log paths without embedding transcripts.

#### Scenario: Many retries
- **WHEN** one task takes 51 runs and 49 others take one each with a history limit of 50
- **THEN** all 50 tasks appear and the repeated task expands to 51 runs while the other rows omit the count

#### Scenario: Live refresh
- **WHEN** the live view refreshes with an expanded task still present
- **THEN** it preserves expansion by cycle identity and displays the same totals as an offline snapshot of that revision

#### Scenario: Waiting for merge
- **WHEN** a Ready PR transfers to monitoring and releases its slot
- **THEN** the task remains visible as waiting outside occupied slots and completed history with its usage intact

### Requirement: Explain delivery and consumption
Both dashboard modes and the status API SHALL show task and PR usage, confirmed merge state, retry causes, worker time, quota pauses and elapsed Ready waits in details. They SHALL expose cache read, cache write and reasoning token counts with independent coverage, preserving unknown values and excluding raw prompts, reasoning content, credentials and tool arguments.

#### Scenario: Mixed provider coverage
- **WHEN** only one of two worker executions reports zero reasoning tokens
- **THEN** the details show zero measured on one of two executions and unknown for the other

#### Scenario: Wait overlaps CI
- **WHEN** a PR spends an hour Ready before merge with CI running during that hour
- **THEN** the hour is labelled elapsed Ready wait without attributing it exclusively to human review

### Requirement: Release outcomes and attempt details
The status API and both dashboard modes SHALL present published and failed version counts separately from task outcomes, distinguish in-progress and unresolved versions and expose expandable per-tag attempts with known status, timestamps and GitHub links. Recovered versions SHALL be a subset of published versions with a confirmed earlier failure.

#### Scenario: Offline and incomplete coverage
- **WHEN** GitHub access fails after a successful refresh
- **THEN** the last observed release data remains visible with its observation time and stale coverage, offline rendering makes no requests and missing data never appears as a measured zero

### Requirement: Detailed slots and fixed workflow progress
Factory Panel SHALL show occupied and free slots, distinguish running and paused work and link occupied cards to their task cycles. Cards SHALL show title, target, workflow, effective worker and model, elapsed time, progress and a single non-wrapping stage rail below the progress message. The rail SHALL distinguish observed completion, active work, waits, errors, skipped and pending stages and show logical review rounds separately from retries.

#### Scenario: Initial coding
- **WHEN** implementation starts on a reviewed issue
- **THEN** the card shows Prepare, Code, PR, Review, Ready and Merge in one row with Code active and no first-pass counters

#### Scenario: Requested fix
- **WHEN** the first fix starts after round one requests changes
- **THEN** the card shows completed Code (2) and active Review with no separate Fix row, while the task timeline identifies the fix

#### Scenario: Review and repair
- **WHEN** a second review follows one fix and the reviewer retries within that round
- **THEN** the card shows Code (2) and active Review ×2 while details expose the extra attempt

#### Scenario: Waiting for merge
- **WHEN** a verified Ready PR enters merge monitoring
- **THEN** Merge is active immediately after completed Ready on the same line, prior counts persist and a released slot no longer shows the old task

#### Scenario: Archive conflict
- **WHEN** an archive enters its first conflict repair while awaiting merge
- **THEN** Archive (2) becomes active and Merge returns to pending until monitoring resumes, without Code or Ready stages or extra counts for retries

#### Scenario: Issue conflict after Ready
- **WHEN** merge monitoring detects a conflict and a repair starts
- **THEN** Ready and Merge return to pending, Code counts one new pass and becomes active, and the repaired head requires fresh Ready evidence and a new review round when enabled

#### Scenario: Narrow slot
- **WHEN** a new active stage lies outside the visible rail
- **THEN** the view scrolls just enough to reveal it and preserves user horizontal scrolling on refresh while the active stage stays unchanged

#### Scenario: Optional stages
- **WHEN** review is disabled or an archive runs without a distinct planning or CI stage
- **THEN** the rail omits inapplicable stages and never marks unobserved work complete

#### Scenario: Live and offline pauses
- **WHEN** a slot waits for a provider
- **THEN** both views show its reason, affected work, known alternatives and absolute retry time when known, and only the live view counts down and updates the last check

### Requirement: Task page survives slot reuse
The dashboard SHALL expose a read-only task page keyed by cycle through occupied slots, waiting PRs and retained history in live and self-contained offline views. It SHALL include issue, PR and branch links where available, start and elapsed time, logical step and review counts, change requests, usage coverage, workflow transitions, round details and an execution timeline.

#### Scenario: Inspect an execution
- **WHEN** a user opens the timeline
- **THEN** each execution shows observed result, provider, start, duration, cost and available local log or transcript path without embedding transcript contents

#### Scenario: Handoff and reuse
- **WHEN** the user opens a slot and its PR transfers to monitoring while the slot starts a different issue
- **THEN** refresh keeps the original cycle open through merge and the new card links to a different cycle

#### Scenario: Offline inspection
- **WHEN** a saved report contains a task with four finished steps and one active step
- **THEN** the page shows five started steps, four finished and one active at snapshot time, with pending measurements labelled and no network calls

#### Scenario: Cycle outside the snapshot
- **WHEN** a requested cycle is absent from the retained data
- **THEN** the page reports that it is unavailable and never redirects to the current slot occupant
