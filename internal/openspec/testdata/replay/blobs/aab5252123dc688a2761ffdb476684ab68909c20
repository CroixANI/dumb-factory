# progress-dashboard Specification

## Purpose

Defines a self-contained embedded HTML dashboard (`go:embed`) that presents active slot progress, past run logs and PR links, and cost/token/duration analytics both as an automatically updated static `dashboard.html` file and optionally over HTTP via `--ui`.

## Requirements

### Requirement: Static HTML dashboard generation
The system SHALL render a self-contained static HTML file at `<stateDir>/dumb-factory/<owner>/<repo>/dashboard.html` on startup and after every recorded run/stage transition so operators can inspect runs and statistics even when `dumb-factory` is stopped.

#### Scenario: Atomic static dashboard update
- **WHEN** a slot starts an issue, changes stage, completes a review round, or finishes a run
- **THEN** `dumb-factory` atomically writes (temp file + rename) an updated self-contained `dashboard.html` (no external CDN assets required) showing active slots, recent runs with PR URLs and log paths, and cost/token/duration summary cards

#### Scenario: Offline inspection
- **WHEN** the factory has stopped and the operator opens the file directly without network access
- **THEN** a timestamped snapshot displays embedded data using only local inline HTML, CSS and vanilla JavaScript
- **AND** harness text is escaped and raw transcripts are excluded from both the page and the JSON API

### Requirement: Optional live HTTP dashboard server (`--ui`)
The system SHALL support an optional `--ui <addr>` CLI flag (e.g. `--ui 127.0.0.1:8080`) that serves the live dashboard HTML and a read-only JSON endpoint (`/api/status`) from the running process until graceful shutdown.

#### Scenario: Serving live dashboard with `--ui`
- **WHEN** the user launches `dumb-factory --ui 127.0.0.1:8080`
- **THEN** `GET /` serves the dashboard HTML, `GET /api/status` returns JSON with active runs, recent history, and aggregated statistics, and the HTTP server shuts down cleanly on `SIGINT`/`SIGTERM`

#### Scenario: HTTP server disabled by default
- **WHEN** `--ui` is omitted
- **THEN** `dumb-factory` binds no network ports and only maintains the static `dashboard.html` file

### Requirement: Provider availability and metric coverage
The dashboard and read-only status API SHALL expose sanitized provider availability and measured sample counts for each usage metric.

#### Scenario: Shared pause and recovery
- **WHEN** several slots wait on the same provider
- **THEN** the live view shows one notice for that provider, affected slots, local reset time if known and a countdown to the next attempt
- **AND** the notice reflects deadline extensions and remains pending until recovery is reported
- **AND** an offline snapshot shows the observation time and absolute deadlines without implying live recovery

#### Scenario: Unknown cost
- **WHEN** only some invocations report cost or tokens
- **THEN** the dashboard and API identify partial totals and distinguish unknown values from measured zeros

### Requirement: Live dashboard reconnection
The live page and status API SHALL identify the server instance, repository and snapshot version. The page SHALL refresh when any of these changes and bound each poll to ten seconds including response bodies.

#### Scenario: Restart with a repeated version
- **WHEN** a new instance serves the same repository and version at the same address
- **THEN** the open tab loads the new snapshot and records its instance ID

#### Scenario: Address reused for another repository
- **WHEN** a different repository takes over the address
- **THEN** the tab title, visible heading and dashboard data all show the repository from the new page

#### Scenario: Stalled response
- **WHEN** either request stalls before headers or while reading JSON or HTML
- **THEN** the page aborts the poll, marks the connection unavailable and retains the previous snapshot
- **AND** polling resumes automatically and a successful poll restores the connected status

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

### Requirement: Factory Panel presentation
The live dashboard and the offline report SHALL use the Factory Panel design system with all styles, scripts and icons embedded in the binary and system fonts only. Both SHALL follow the system colour scheme, honor an explicit light or dark `data-theme` and show the header, provider pauses, active slots and task summary before usage. Both views SHALL stay read-only, limiting controls to local filtering, sorting, expansion, navigation, copying and theme switching.

#### Scenario: Light and dark themes
- **WHEN** the system colour scheme is light or dark and no theme is forced
- **THEN** both views render every block with the matching Factory Panel tokens

#### Scenario: Offline report without network
- **WHEN** a saved report is opened from disk with no network access
- **THEN** it renders completely, makes no requests, runs no countdown timers and shows retry times as absolute times

#### Scenario: Screen order
- **WHEN** a provider is paused while slots are occupied
- **THEN** the pause notice, slots and task summary precede usage, and task history and release outcomes appear only as links to their pages

### Requirement: Theme switch
Both views SHALL offer a header button that switches between the light and dark themes. The choice SHALL be kept in browser storage and override the system colour scheme. Without a stored choice the system colour scheme SHALL apply.

#### Scenario: Switching the theme
- **WHEN** the viewer presses the theme button in either view
- **THEN** the page changes to the other theme, keeps it across reloads and live updates, and applies it before the body renders

#### Scenario: Browser storage unavailable
- **WHEN** browser storage is unavailable
- **THEN** the page loads with the system theme and the button still switches the theme until reload

### Requirement: Readable states on every screen
Factory Panel SHALL label every status with a word and a glyph so that colour is never the only signal. It SHALL show measurement coverage next to every usage metric, distinguish unknown values from measured zeros and show an explicit empty state. Pages SHALL fit screens from 360 CSS pixels wide without horizontal page scrolling, keeping wide content scrollable inside its own block.

#### Scenario: Missing usage data
- **WHEN** a task has no reported cost
- **THEN** its cost reads as unknown and never as zero

#### Scenario: Empty history
- **WHEN** no run has been recorded
- **THEN** history and usage state that there is no data

#### Scenario: Narrow screen
- **WHEN** the dashboard is 360 pixels wide with long titles and branch names
- **THEN** the page has no horizontal scrollbar and every block remains usable

### Requirement: Separate history and release pages
Both views SHALL show task history and release outcomes on two separate pages instead of the main page, which SHALL link to both. Each page SHALL have its own address, a link back and SHALL work in the self-contained offline report without requests. Task history SHALL show 10 tasks per page with previous and next controls and the current position.

#### Scenario: Open and leave a page
- **WHEN** the user opens task history or release outcomes from the main page and reloads it
- **THEN** the same page stays open and both its back link and browser back return to the main page

#### Scenario: Paginate a filtered history
- **WHEN** the user filters or sorts a history longer than one page
- **THEN** the filter and order apply to every retained task, the first page opens and further pages continue the same order

#### Scenario: Return from a task
- **WHEN** the user opens a task from a later history page and goes back
- **THEN** the same history page returns with its filter and sorting

#### Scenario: Page no longer exists
- **WHEN** the address or an update leaves the selected page beyond the last one
- **THEN** the last page is shown, and an empty history shows its empty state without page controls

### Requirement: History and usage controls
Both views SHALL offer a task history status filter with the choices All, Succeeded and Failed, applied to the task outcome, with All selected by default and including every other outcome. History SHALL list finished tasks by latest effective update, newest first, and let the user sort them by start time in either direction. Usage SHALL offer Provider, Provider / model and Role tabs with Provider selected by default.

#### Scenario: Filter history
- **WHEN** the user selects Failed in a history with succeeded, failed and escalated tasks
- **THEN** only failed tasks are listed and summary totals do not change

#### Scenario: Sort history
- **WHEN** the user activates the Started column
- **THEN** tasks are ordered by start time and a second activation reverses the order

#### Scenario: Group usage
- **WHEN** the user selects the Role tab in a saved offline report
- **THEN** usage is grouped by role without any request

### Requirement: View state survives live updates
The live dashboard SHALL preserve page scroll position, keyboard focus, the selected usage tab, the status filter, sorting, the history page, expanded tasks and runs and the open page across content updates. On connection loss it SHALL keep the last received content, show that the connection is lost and show the time of the last successful check.

#### Scenario: Update while reading history
- **WHEN** a new snapshot arrives while the user has a filtered, sorted history with an expanded task and a focused control
- **THEN** the content updates and the filter, sorting, expansion, focus and scroll position remain

#### Scenario: Expanded entry disappears
- **WHEN** an update no longer contains the focused or expanded entry
- **THEN** the page renders the update and keeps the remaining view state

#### Scenario: Connection lost
- **WHEN** a poll fails
- **THEN** the last content stays visible with a lost connection badge and the last successful check time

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
