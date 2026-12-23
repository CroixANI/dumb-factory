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
