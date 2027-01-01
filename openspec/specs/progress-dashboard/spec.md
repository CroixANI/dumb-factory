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
The dashboard and read-only status API SHALL expose sanitized provider availability, including paused model groups when known, and measured sample counts for each usage metric.

#### Scenario: Shared pause and recovery
- **WHEN** several slots wait on the same provider
- **THEN** the live view shows the pause once, on the provider limit row of that provider or model group, with affected slots, local reset time if known and a countdown to the next attempt
- **AND** the row reflects deadline extensions and remains pending until recovery is reported
- **AND** an offline snapshot shows the observation time and absolute deadlines without implying live recovery

#### Scenario: Unknown cost
- **WHEN** only some invocations report cost or tokens
- **THEN** the dashboard and API identify partial totals and distinguish unknown values from measured zeros

### Requirement: Live dashboard reconnection
The live page and status API SHALL identify the server instance, repository and snapshot version. The page SHALL refresh when any of these changes and bound each poll to ten seconds including response bodies. The live page SHALL also carry a fingerprint of its embedded styles, scripts and templates. When a refreshed page carries another fingerprint, the tab SHALL reload as a whole and SHALL NOT place the new content under the old styles and scripts. The offline report SHALL carry no fingerprint.

#### Scenario: Restart with a repeated version
- **WHEN** a new instance serves the same repository and version at the same address
- **THEN** the open tab loads the new snapshot and records its instance ID

#### Scenario: Restart with changed assets
- **WHEN** a new instance with other embedded styles, scripts or templates serves the address of an open tab
- **THEN** the tab reloads as a whole, keeps the address fragment and the chosen theme, and does not replace the content first

#### Scenario: Address reused for another repository
- **WHEN** a different repository takes over the address
- **THEN** the tab title, visible heading and dashboard data all show the repository from the new page

#### Scenario: Stalled response
- **WHEN** either request stalls before headers or while reading JSON or HTML
- **THEN** the page aborts the poll, marks the connection unavailable and retains the previous snapshot
- **AND** polling resumes automatically and a successful poll restores the connected status

### Requirement: Grouped task history
Live HTML, offline reports and the status API SHALL share task outcomes, secondary physical run totals and recent completed cycles grouped before truncation. Both views SHALL present one row per cycle with summed cost and available PR links. The row SHALL link to the task page, which SHALL expose ordered run and step attempts with status, timing, provider, usage and available log paths without embedding transcripts.

#### Scenario: Many retries
- **WHEN** one task takes 51 runs and 49 others take one each with a history limit of 50
- **THEN** all 50 tasks appear once each and the page of the repeated task lists 51 runs

#### Scenario: Live refresh
- **WHEN** the live view refreshes with the focused task still present
- **THEN** it keeps the focus by cycle identity and displays the same totals as an offline snapshot of that revision

#### Scenario: Waiting for merge
- **WHEN** a Ready PR transfers to monitoring and releases its slot
- **THEN** the task remains visible as waiting outside occupied slots and completed history with its usage intact

### Requirement: Explain delivery and consumption
Both dashboard modes and the status API SHALL show task and PR usage, confirmed merge state, retry causes, worker time, quota pauses and elapsed Ready waits on task pages. They SHALL expose cache read, cache write and reasoning token counts with independent coverage, preserving unknown values and excluding raw prompts, reasoning content, credentials and tool arguments.

#### Scenario: Mixed provider coverage
- **WHEN** only one of two worker executions reports zero reasoning tokens
- **THEN** the details show zero measured on one of two executions and unknown for the other

#### Scenario: Wait overlaps CI
- **WHEN** a PR spends an hour Ready before merge with CI running during that hour
- **THEN** the hour is labelled Ready wait without attributing it exclusively to human review

#### Scenario: Where the time went
- **WHEN** a user opens the page of a task with coding, a fix, a review, a quota pause and a Ready wait
- **THEN** the page shows code time including the fix, review time, Ready wait and quota pauses separately, counts the pause once and does not claim that they add up to the elapsed time

#### Scenario: Unmeasured time
- **WHEN** a task has an active step or steps without a recorded duration
- **THEN** their time reads as pending, partial or unknown and never as a measured zero

#### Scenario: Open work without an execution
- **WHEN** a running task has measured earlier steps and has opened a review round, or entered a fix or conflict repair, whose execution has not started
- **THEN** the time of that part and of agents shows the measured sum with a pending label

#### Scenario: Task ended before a review ran
- **WHEN** a task stopped with an open review round that has no execution
- **THEN** the round reads as having no verdict, and review and agent time read as partial or unknown and never as pending

#### Scenario: Recovered merge monitoring
- **WHEN** a recovered task has only a host merge wait and its code stage is unknown
- **THEN** the time of agents, code, review and quota pauses reads as unknown

### Requirement: Release outcomes and attempt details
The status API and both dashboard modes SHALL present published and failed version counts separately from task outcomes, and distinguish in-progress and unresolved versions. The status API SHALL expose per-tag attempts with known status, timestamps and GitHub links. Recovered versions SHALL be a subset of published versions with a confirmed earlier failure.

#### Scenario: Release cards in live and offline views
- **WHEN** either dashboard lists versions
- **THEN** it SHALL show one non-expanding card per version with its tag linked to the GitHub Release when known, a state chip with `released` for published versions and any recovered, prerelease and draft marks
- **AND** each card SHALL show the milestone, publication date, time from the first merge, merged PR count and first five PR numbers in data order as plain text
- **AND** an escalated version SHALL show the reason or state that none is available

#### Scenario: Attempt counts and links
- **WHEN** either dashboard shows publication attempts
- **THEN** a version card SHALL show the attempt count as a link to the latest run if an attempt failed and omit the count otherwise
- **AND** the card SHALL state when attempts are unknown
- **AND** only when unassigned attempts exist, the dashboard SHALL show their count and a link to their latest run on one line

#### Scenario: Warning independent of failure counts
- **WHEN** a read is partial for any reason or stored attempts are not being read and have never been read completely
- **THEN** both dashboards SHALL show one muted line above the cards warning that publication attempts are incomplete and earlier failures may be missing, even if no card counts a failure

#### Scenario: Many pull requests
- **WHEN** a version has 36 merged pull requests
- **THEN** its card shows the first five numbers followed by `and 31 more`

#### Scenario: Failed attempt
- **WHEN** a version has two attempts and one failed
- **THEN** its card reads `2 attempts · 1 failed` and links the latest run

#### Scenario: Partly read attempts
- **WHEN** some earlier publication attempts have not been read
- **THEN** one line above the cards says that attempts are incomplete and earlier failures may be missing, and a complete read shows no such line

#### Scenario: Failed read after a partial one
- **WHEN** attempts were only ever read partly and the next read fails
- **THEN** the line stays above the cards, while a failed read after a complete one shows the stale notice without it

#### Scenario: Offline and incomplete coverage
- **WHEN** GitHub access fails after a successful refresh
- **THEN** the last observed release data remains visible with a stale notice and the time of the last complete read, offline rendering makes no requests and missing data never appears as a measured zero

### Requirement: Detailed slots and fixed workflow progress
Factory Panel SHALL show occupied and free slots, distinguish running and paused work and link occupied cards to their task cycles. Cards SHALL show the task link, a short pull request link once there is one, the status, title, elapsed time, the name of a review fix or conflict repair and a single non-wrapping stage rail. An issue card SHALL mention the absence of a PR only during preparation or coding and only if it has no PR.

#### Scenario: Stage and task details
- **WHEN** the panel shows a task's progress
- **THEN** the rail SHALL distinguish observed completion, active work, waits, errors, skipped and pending stages and separate logical review rounds from retries
- **AND** the task page SHALL show the workflow, effective worker and model, start time, branch and log path
- **AND** the status API SHALL report the progress message and the pages SHALL omit it

#### Scenario: Work outside configured slots
- **WHEN** work such as a release archive or a published PR repair occupies no configured slot
- **THEN** its card SHALL name the work and state that it runs outside the slots
- **AND** the panel SHALL count it beside the slot count and exclude it from busy slots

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
- **WHEN** a new active stage lies outside the visible part of a rail on a card or a task page
- **THEN** the view scrolls just enough to reveal it and preserves user horizontal scrolling on refresh while the active stage stays unchanged

#### Scenario: Optional stages
- **WHEN** review is disabled or an archive runs without a distinct planning or CI stage
- **THEN** the rail omits inapplicable stages and never marks unobserved work complete

#### Scenario: Release archive without a slot
- **WHEN** a release archive runs while both configured slots are free
- **THEN** the count reads `0 / 2` with one work item outside the slots, the archive has its own labelled card and the page does not say that nothing runs

#### Scenario: Task without a pull request
- **WHEN** a slot codes or publishes an issue that has no pull request
- **THEN** its card says that the pull request opens after coding, then that it is being checked and published once publishing starts, and the line disappears when the pull request opens

#### Scenario: Live and offline pauses
- **WHEN** a slot waits for a provider
- **THEN** both views show its reason, affected work, known alternatives and absolute retry time when known, and only the live view counts down and updates the last check

### Requirement: Factory Panel presentation
The live dashboard and the offline report SHALL use the Factory Panel design system with all styles, scripts and icons embedded in the binary and system fonts only. Both SHALL follow the system colour scheme, honor an explicit light or dark `data-theme` and open on Now, which shows needs attention, active slots, waiting PRs, provider limits and the Today summary in this order.

#### Scenario: Light and dark themes
- **WHEN** the system colour scheme is light or dark and no theme is forced
- **THEN** both views render every block with the matching Factory Panel tokens

#### Scenario: Offline report without network
- **WHEN** a saved report is opened from disk with no network access
- **THEN** it renders completely, makes no requests, runs no countdown timers and shows retry times as absolute times

#### Scenario: Screen order
- **WHEN** a provider is paused while slots are occupied and a PR waits for its merge
- **THEN** Now shows needs attention first, then slots, the waiting PR, provider limits with the pause and Today, while task history, release outcomes and usage appear in their own sections

### Requirement: Theme switch
Both views SHALL offer a header button that switches between the light and dark themes. The choice SHALL be kept in browser storage and override the system colour scheme. Without a stored choice the system colour scheme SHALL apply.

#### Scenario: Switching the theme
- **WHEN** the viewer presses the theme button in either view
- **THEN** the page changes to the other theme, keeps it across reloads and live updates, and applies it before the body renders

#### Scenario: Browser storage unavailable
- **WHEN** browser storage is unavailable
- **THEN** the page loads with the system theme and the button still switches the theme until reload

### Requirement: Readable states on every screen
Factory Panel SHALL label every status with a word and a glyph so that colour is never the only signal. It SHALL show measurement coverage with every usage metric, except where `Compact History task rows` and `Task page survives slot reuse` say otherwise. Every screen SHALL distinguish unknown values from measured zeros and show an explicit empty state. Pages SHALL fit screens from 360 CSS pixels wide without horizontal page scrolling, keeping wide content scrollable inside its own block.

#### Scenario: Missing usage data
- **WHEN** a task has no reported cost
- **THEN** its cost reads as unknown and never as zero

#### Scenario: Empty history
- **WHEN** no run has been recorded
- **THEN** history and usage state that there is no data

#### Scenario: Narrow screen
- **WHEN** the dashboard is 360 pixels wide with long titles and branch names
- **THEN** the page has no horizontal scrollbar and every block remains usable

### Requirement: History and usage controls
Both views SHALL filter task history by outcome with All (default), Succeeded, Failed and Other. Other SHALL include all remaining finished outcomes, including escalated, interrupted and unknown. History SHALL list finished tasks by latest effective update, newest first, and allow sorting by start time in either direction. The current order's name SHALL be available only to assistive technology.

#### Scenario: History order on a narrow screen
- **WHEN** the viewport is at most 700 CSS pixels wide
- **THEN** History SHALL hide the sort control and apply the order from the address

#### Scenario: Filter history
- **WHEN** the user selects Failed in a history with succeeded, failed and escalated tasks
- **THEN** only failed finished tasks are listed and the outcome distributions and usage totals do not change

#### Scenario: Filter other outcomes
- **WHEN** the user selects Other in a history with succeeded, failed, escalated and interrupted tasks
- **THEN** only the escalated and interrupted tasks are listed

#### Scenario: Sort history
- **WHEN** the user activates the Started column on a screen wider than 700 CSS pixels
- **THEN** tasks are ordered by start time and a second activation reverses the order

#### Scenario: Group usage
- **WHEN** the user selects the Role tab in a saved offline report
- **THEN** usage is grouped by role without any request

### Requirement: View state survives live updates
The live dashboard SHALL preserve page scroll position, keyboard focus, the open section or task page, the selected History tab, usage tab and trend metric, the status filter, sorting, the history page, the focused task link and release card link, expanded runs, expanded Usage and task page details and the result of copying a path across content updates. On connection loss it SHALL keep the last received content, show that the connection is lost and show the time of the last successful check.

#### Scenario: Update while reading history
- **WHEN** a new snapshot arrives while the user has a filtered, sorted history with a focused task link
- **THEN** the content updates and the filter, sorting, focus and scroll position remain

#### Scenario: Update while reading usage
- **WHEN** a new snapshot arrives while the user has Usage open with tokens and the Role tab selected and the details block expanded
- **THEN** Usage stays open with tokens and the Role tab selected and the details block expanded

#### Scenario: Expanded entry disappears
- **WHEN** an update no longer contains the focused or expanded entry
- **THEN** the page renders the update and keeps the remaining view state

#### Scenario: Connection lost
- **WHEN** a poll fails
- **THEN** the last content stays visible with a lost connection badge and the last successful check time

### Requirement: Task page survives slot reuse
Live and self-contained offline dashboards SHALL link occupied slots, waiting PRs and retained history to a read-only task page keyed by cycle. The title SHALL omit the same template prefixes as History. The page SHALL link the issue when repository and number are known and include available PR and branch links, start and elapsed time, logical step and review counts, change requests, usage coverage, round details and an execution timeline.

#### Scenario: Task detail blocks
- **WHEN** the task page opens
- **THEN** blocks closed by default SHALL contain workflow transitions with identifiers, each review round's start and verdict times, full usage with pull requests, retry causes, elapsed, worker and host time to the second and runs
- **AND** a fully measured token count or fully measured round or execution cost MAY show coverage only in a tooltip and in these blocks

#### Scenario: Review round numbering and coverage
- **WHEN** the page counts rounds for a task
- **THEN** all counts SHALL include rounds known only from executions and those known only from details, with a notice when details cover only some rounds
- **AND** each round SHALL show its number with the round limit in a tooltip
- **AND** executions, failures, duration and cost for a round and its fixes SHALL include every matching execution across ordinary and resumed runs
- **AND** cost coverage SHALL count only executions reporting cost, separately for reviews and fixes

#### Scenario: Source of a round verdict
- **WHEN** the page displays a round
- **THEN** only round details SHALL determine its outcome, with a verdict time or an explicit unknown time for a recorded verdict
- **AND** a round without a verdict SHALL omit the verdict time and show review in progress only for the current round of a running task
- **AND** if only an execution returned a verdict, the page SHALL show no outcome from it and state that the verdict is unconfirmed

#### Scenario: Log paths in the execution timeline
- **WHEN** an execution has a log path
- **THEN** the timeline SHALL abbreviate the user's home folder as `~` and show the full path in a tooltip
- **AND** it SHALL NOT abbreviate a home folder that is a filesystem root, including `/` or a drive root

#### Scenario: Inspect an execution
- **WHEN** a user opens the timeline
- **THEN** each execution shows observed result, provider, start, duration, cost and available local log or transcript path without embedding transcript contents

#### Scenario: Full task records
- **WHEN** a user opens the closed blocks of a task with several runs
- **THEN** they show the transitions, cycle, runs, branch, start and verdict times of review rounds, elapsed and worker time to the second, usage per pull request with cache and reasoning tokens, merge states, retry causes and every run with its steps

#### Scenario: Partly recorded review rounds
- **WHEN** a task had two review rounds, details exist for one, and only one of its two review executions reported a cost
- **THEN** every place shows two rounds, the page states that details exist for one of two, and the round cost reads as partial, measured on one of two executions

#### Scenario: Resumed review of an interrupted round
- **WHEN** a review is interrupted and a resumed run reviews the same round again
- **THEN** the round reads as in review with both executions and partial cost coverage while the second one runs, and after the approval is accepted it shows the verdict, its time, the findings and the review link

#### Scenario: Resumed review that requests changes
- **WHEN** a resumed run accepts requested changes, pushes the fix and approves the new head
- **THEN** the task counts one change request and two rounds, the first round links the fix and the second one is approved

#### Scenario: Discarded review result
- **WHEN** a resumed reviewer approves and the factory rejects the result because the checkout changed
- **THEN** the round shows no approval and states that the verdict is not confirmed

#### Scenario: Resumed run without round details
- **WHEN** a snapshot holds a resumed run of an older version whose review execution approved the round
- **THEN** the page still renders, and the round has no verdict and states that the verdict is not confirmed

#### Scenario: Rounds known from different records
- **WHEN** a finished review execution has no round details and the next round opens before its first execution
- **THEN** every place shows two rounds and the page states that details exist for one of two

#### Scenario: Handoff and reuse
- **WHEN** the user opens a slot and its PR transfers to monitoring while the slot starts a different issue
- **THEN** refresh keeps the original cycle open through merge and the new card links to a different cycle

#### Scenario: Offline inspection
- **WHEN** a saved report contains a task with four finished steps and one active step
- **THEN** the page shows five started steps, four finished and one active at snapshot time, with pending measurements labelled and no network calls

#### Scenario: Cycle outside the snapshot
- **WHEN** a requested cycle is absent from the retained data
- **THEN** the page reports that it is unavailable and never redirects to the current slot occupant

### Requirement: Dashboard sections and addresses
Both views SHALL split the dashboard into three sections, Now, History and Usage, with Now as the default. The sections SHALL be parts of one self-contained document, so switching between them needs no request. Each section and the History release tab SHALL have an address that survives a reload and works with browser back. The former release page address `#view=releases` SHALL open the History release tab. Task pages SHALL open from any section and return to the section that opened them.

#### Scenario: Default section
- **WHEN** the dashboard opens without an address or with an unknown view
- **THEN** it shows Now

#### Scenario: Reload and back
- **WHEN** the user opens Usage from Now, reloads the page and goes back
- **THEN** Usage stays open after the reload and browser back returns to Now

#### Scenario: Older release link
- **WHEN** the user opens a saved link to `#view=releases`
- **THEN** History opens with the Release outcomes tab selected

#### Scenario: Offline sections
- **WHEN** a saved report is opened without network access
- **THEN** all three sections, both History tabs and task pages open without a request

### Requirement: Section navigation
Both views SHALL offer one navigation element with links to Now, History and Usage and mark the selected section for assistive technology. On screens up to 700 CSS pixels wide the same element SHALL become a bar fixed to the bottom of the viewport with a glyph and a label per item, each at least 44 CSS pixels high. The bar SHALL respect the device safe area and never cover page content.

#### Scenario: Wide screen
- **WHEN** the dashboard is wider than 700 CSS pixels
- **THEN** the three links appear in the header and the selected one is marked as the current page

#### Scenario: Bottom bar
- **WHEN** the dashboard is 390 CSS pixels wide and the user scrolls to the end of History
- **THEN** the bar stays visible at the bottom, the last entry is fully readable above it and each item is at least 44 CSS pixels high

### Requirement: Needs attention
Now SHALL start with a needs-attention block when a PR needs its owner, a slot waits for a provider or a provider limit window is ahead of pace. Otherwise the block SHALL be absent. Uncollected values and outdated windows SHALL never trigger it. The first entry SHALL count and link all PRs needing the owner. Other entries SHALL name the slot's task or the provider and model group, give the reason and show the known resume or projected limit time.

#### Scenario: Waiting slot
- **WHEN** a slot waits for a paused provider with a known next attempt
- **THEN** the block links to the task, names the provider and shows the absolute time of the next attempt, and only the live view adds a countdown

#### Scenario: Window ahead of pace
- **WHEN** a five-hour window was 72% used after 41% of its duration
- **THEN** the block names the provider and window and shows the projected time of reaching the limit

#### Scenario: Nothing to report
- **WHEN** no PR needs the owner, no slot waits and no window is ahead of pace
- **THEN** the block is not rendered

### Requirement: PRs that need the owner
Waiting PRs on Now SHALL list open factory PRs labelled `automation-stopped` or `needs-human-review` and Drafts left for `resume` ahead of and visibly distinct from PRs awaiting merge. It SHALL exclude other authors' PRs, forks and PRs lacking both an agent label and a review record. The live dashboard, offline report and status API SHALL show the same list for every `max_open_issue_prs` setting.

#### Scenario: One place for owner action
- **WHEN** a PR needs the owner
- **THEN** it SHALL appear only once, with its status, reason in words, next step and links to the PR and any known issue
- **AND** the reason SHALL match the current label or read as unknown if the factory recorded none
- **AND** a labelled PR awaiting merge in a slot SHALL count toward needs attention and show its status, reason and next step only on the slot card

#### Scenario: Eligibility for a resume command
- **WHEN** the dashboard lists a PR for the owner
- **THEN** it SHALL offer `dumb-factory resume --pr N` only if the read-only resume checks passed with the current settings in the last five minutes
- **AND** a change to the PR, its review record or competing issue claims SHALL remove the command until a new check passes
- **AND** without that proof the PR SHALL remain listed without the command, even when review is disabled

#### Scenario: Owner list across runs
- **WHEN** a run or foreground resume ends, including during a single batch
- **THEN** the factory SHALL refresh the list and preserve it across restarts
- **AND** a failed GitHub read SHALL keep the last list and mark it as stale even if empty
- **AND** a second stop signal SHALL cancel the final read without changing the result of a foreground resume that reached verified Ready

#### Scenario: Review limit reached
- **WHEN** the reviewer still requests changes in round 3 of 3 and the factory stops with a labelled Draft
- **THEN** its card is the first in Waiting PRs, reads `Human review required` and `review limit reached (3/3)`, and offers no resume command

#### Scenario: Draft left at shutdown
- **WHEN** a shutdown leaves an unlabelled Draft and the checks of `resume` pass
- **THEN** its card reads `Resume required` and names `dumb-factory resume --pr N`

#### Scenario: Restart without a reviewer
- **WHEN** the factory restarts with the reviewer disabled after a shutdown left an unlabelled Draft
- **THEN** its card stays and offers no resume command

#### Scenario: Another PR claims the issue
- **WHEN** another open PR claims the issue of a Draft whose card names the resume command
- **THEN** the next read of the open PRs removes the command, and the command returns after the other PR is closed and a new check passes

#### Scenario: Resume check gets old
- **WHEN** the checks of `resume` cannot be repeated for 5 minutes, also across a restart
- **THEN** the card stays without the resume command

#### Scenario: Label set by a person
- **WHEN** a person adds `needs-human-review` to a factory PR
- **THEN** its card shows an unknown reason

#### Scenario: Label set again
- **WHEN** a person removes `automation-stopped` and adds it again
- **THEN** its card shows an unknown reason and offers no resume command

#### Scenario: Label on a PR in a slot
- **WHEN** a person adds `needs-human-review` to a PR that waits for its merge in a slot
- **THEN** the needs-attention block counts it, and its slot card shows the status, reason and next step

#### Scenario: Automation continues
- **WHEN** the PR is merged or closed, its label is removed or a resume runs
- **THEN** its card disappears

#### Scenario: GitHub read fails
- **WHEN** the open PRs cannot be read
- **THEN** the last list stays with the time of its read and a note about the failure

### Requirement: Provider limits
Now SHALL show one row per configured provider, or one per model group for separate quotas. Each row SHALL show the reported five-hour and weekly usage percentages and a bar marking elapsed time in the five-hour window, falling back to the weekly window if the five-hour window is absent. A row without a reading for a known window SHALL show both windows.

#### Scenario: Wide limit row
- **WHEN** the screen is wider than 700 CSS pixels
- **THEN** the row SHALL show reset times and the projected limit time for a window ahead of pace on one line, with the observation time in a tooltip

#### Scenario: Compact limit row
- **WHEN** the screen is at most 700 CSS pixels wide
- **THEN** the row SHALL keep its name, percentages, bar and one short reset line for the five-hour window or, if that window or its reset time is missing, the weekly window
- **AND** a window ahead of pace SHALL replace that line with its own reset and projected limit time
- **AND** the row SHALL keep stale, out-of-date, ended-window and `no data yet` marks visible and hide other limit details

#### Scenario: Row on a phone
- **WHEN** the dashboard is 390 CSS pixels wide and a row has a five-hour window on pace with a known reset time
- **THEN** the row shows that reset time without the weekly reset and the observation time

#### Scenario: Separate model groups
- **WHEN** one provider reports quotas for two model groups
- **THEN** each group has its own row with its own windows

#### Scenario: Window without a percentage
- **WHEN** a read reports a window without its used percentage
- **THEN** the percentage is not presented as a measured zero

#### Scenario: Expired window
- **WHEN** the reset time of a window has passed when the page is rendered
- **THEN** the row marks the value as out of date and shows no projection

### Requirement: Provider status on limit rows
A pause without a model group SHALL apply to the whole provider. Only the live view SHALL count down to the next attempt.

#### Scenario: Provider status on a wide screen
- **WHEN** a provider is paused or probing on a screen wider than 700 CSS pixels
- **THEN** its row SHALL show the status glyph and word, reason, absolute time of the next attempt, provider reset time, observation time and affected slots and cycles

#### Scenario: Provider status on a narrow screen
- **WHEN** the screen is at most 700 CSS pixels wide
- **THEN** a paused or probing row SHALL limit status details to the glyph, word, next attempt and live countdown
- **AND** other rows SHALL omit provider status

#### Scenario: One group paused
- **WHEN** one provider reports quotas for two model groups and only one of them is paused
- **THEN** only the row of the paused group shows the pause

#### Scenario: Pause without limit data
- **WHEN** a provider is paused and its limit windows were never read
- **THEN** on a wide screen its row shows every fact of the pause, and its percentages are labelled as `no data yet`

#### Scenario: Provider without a pause
- **WHEN** a configured provider is available, recovered or has an unknown status
- **THEN** its row shows neither that status nor a next attempt, and the status API reports the status

### Requirement: Limit pace projection
The dashboard SHALL compute the pace of a limit window from the used percentage, the observation time, the window length and the reset time when it renders a snapshot. A window SHALL count as ahead of pace when the used percentage is at least 10, below 100 and above the elapsed share of the window at the observation time. The projected limit time SHALL be shown only when it falls before the reset. The status API SHALL report the observed values without the projection.

#### Scenario: Same statement in both views
- **WHEN** the offline report and the live page render the same snapshot
- **THEN** both show the same projected limit time regardless of when the reader opens them

#### Scenario: Incomplete values
- **WHEN** the percentage, window length or reset time is missing or invalid, or the value was observed outside its window
- **THEN** the window is not ahead of pace and has no projected limit time

### Requirement: Today summary
Now SHALL summarize the current UTC day at snapshot time with runs by outcome, cost, tokens and average step duration, state that the day is UTC and link to Usage. Cost and tokens SHALL show their coverage.

#### Scenario: Partly measured day
- **WHEN** 12 of today's 18 steps report a cost
- **THEN** the cost is shown as the sum of the measured steps with a coverage of 12 of 18

#### Scenario: Day without work
- **WHEN** no run started and no step finished on the current UTC day
- **THEN** the summary shows no runs and states that cost, tokens and duration have no data

### Requirement: History tabs
History SHALL offer Tasks (default) and Release outcomes tabs. Both outcome distributions SHALL stay visible above the row shared by the History title and tabs. The tabs SHALL wrap below the title when space runs out. The Tasks tab SHALL show open tasks above finished tasks and omit the open section when empty.

#### Scenario: Release outcomes tab content
- **WHEN** the operator selects Release outcomes
- **THEN** the tab SHALL keep stale or unavailable notices, versions and unassigned attempts, with no count tiles or source coverage beyond the partial-read notice
- **AND** the caption SHALL show the published release count for the last seven days when exact and indicate when some versions are omitted

#### Scenario: Open release outcomes
- **WHEN** the user selects Release outcomes
- **THEN** the version cards replace the task lists and both distributions stay in place

#### Scenario: Open tasks
- **WHEN** a task is running and another waits for its merge
- **THEN** both appear above the finished tasks and are not affected by the status filter

### Requirement: History outcome distributions
Each distribution SHALL use a bordered card with a heading, explanation, bar and legend listing exact counts for every outcome, including zeros. The total line SHALL be available only to assistive technology. Screens at least 360 CSS pixels wide SHALL keep the explanation. Counts SHALL include running and waiting tasks, count each task or release once across retries or publication attempts and separate unresolved releases when present.

#### Scenario: Retries do not add entries
- **WHEN** a task failed twice before it succeeded and a release was published on its second attempt
- **THEN** each distribution counts one entry

#### Scenario: Release data unavailable
- **WHEN** release data has never been read successfully
- **THEN** the release distribution states that the data is unavailable and shows no measured counts

#### Scenario: Zero counts
- **WHEN** no task failed
- **THEN** the legend shows a failed count of zero and the bar has no failed segment

### Requirement: Paginated task history
Both views SHALL show the finished tasks in the History Tasks tab, 10 per page, with a caption below the status filter that names the number of retained tasks, previous and next controls and the range of the shown tasks. Narrow screens SHALL show the controls on one line and keep the range only for assistive technology. The page number, status filter and sort order SHALL be part of the address.

#### Scenario: Paginate a filtered history
- **WHEN** the user filters or sorts a history longer than one page
- **THEN** the filter and order apply to every retained task, the first page opens and further pages continue the same order

#### Scenario: Return from a task
- **WHEN** the user opens a task from a later history page and goes back
- **THEN** the same history page returns with its filter and sorting

#### Scenario: Page no longer exists
- **WHEN** the address or an update leaves the selected page beyond the last one
- **THEN** the last page is shown, and an empty history shows its empty state without page controls

### Requirement: Usage trend and breakdown
Usage SHALL show a daily trend for seven UTC days ending on the snapshot day, with a switch between cost and input and output tokens. It SHALL mark partly measured days, show the seven-day total with coverage and break down the same period by provider, provider and model, and role. Every block SHALL name its period.

#### Scenario: Breakdown row metrics
- **WHEN** Usage groups agent steps
- **THEN** each row SHALL show short cost, step count, average duration, input and output tokens and coverage, naming the metric when cost and token coverage differ
- **AND** agent steps with no reported provider SHALL remain visible as unknown

#### Scenario: Factory steps in the breakdown
- **WHEN** the factory performs a step such as waiting for a merge
- **THEN** only the role breakdown SHALL include it, with step count and average duration

#### Scenario: Full usage details
- **WHEN** the operator opens Usage
- **THEN** one block closed by default SHALL hold every metric per key including cache and reasoning tokens, all-time totals and the split between attributed and unattributed task usage, all with coverage

#### Scenario: Switch the metric
- **WHEN** the user selects tokens in a saved offline report
- **THEN** the trend shows tokens per day without a request

#### Scenario: Days without work
- **WHEN** no work was recorded on one of the seven days
- **THEN** the trend keeps the day in its place as a day without work

#### Scenario: Partly measured week
- **WHEN** cost is measured on 129 of 136 steps of the week
- **THEN** the trend shows the total with a partial mark and 129/136 measured

#### Scenario: Different coverage of cost and tokens
- **WHEN** a provider reported tokens for 31 of 32 steps and no cost
- **THEN** its cost reads unknown and its row names 0/32 for cost and 31/32 for tokens

#### Scenario: Merge waits
- **WHEN** the week has merge waits and an agent step without a reported provider
- **THEN** the provider and model breakdowns show only the agent step as unknown, and the role breakdown shows the merge waits without cost, tokens or coverage

#### Scenario: Seven-day breakdown
- **WHEN** the snapshot has a breakdown for the last seven days
- **THEN** the page shows it, names its first and last day and leaves out older work

#### Scenario: Seven days without work
- **WHEN** no step counts on any of the seven days
- **THEN** each breakdown list is empty and the older work stays in the all-time totals

#### Scenario: Snapshot without the seven days
- **WHEN** the snapshot has no breakdown for the last seven days
- **THEN** the page shows the measured breakdown of all recorded history and labels it as such

### Requirement: Usage of the last seven days
The snapshot and the status API SHALL report in `aggregates.last_7_days` the usage by provider, model and role of the UTC day of the snapshot and the six days before it, with `from` and `to` naming the first and last day. A step SHALL count on the same day as in `by_day`. The lists SHALL follow the types, sort order, coverage and execution deduplication of the all-time lists and SHALL be empty, not `null`, without work. A published snapshot SHALL NOT change afterwards.

#### Scenario: New day without run changes
- **WHEN** the factory publishes a snapshot on a new UTC day and no run has changed
- **THEN** the window ends on the new day and the earlier snapshot keeps its window

### Requirement: Release milestone of a version
The factory SHALL give a release version the GitHub milestone whose title has the version's tag as its first word. With no such milestone or with more than one, `milestone` and `pull_requests` SHALL be `null`.

#### Scenario: Matching by title
- **WHEN** the only milestone for `release/0.0.7` is titled `release/0.0.7` followed by more words
- **THEN** the version has that milestone

#### Scenario: Tag without a milestone
- **WHEN** a release tag was pushed by hand and no milestone title starts with it
- **THEN** `milestone` and `pull_requests` are `null` and the page reads `no data yet`

#### Scenario: Two milestones for one tag
- **WHEN** two milestone titles start with the same tag
- **THEN** `milestone` and `pull_requests` are `null`

### Requirement: Pull requests of a release
The `pull_requests` of a version SHALL list the merged pull requests assigned to its milestone, including the archive pull request, ordered by merge time. Pull requests without the milestone SHALL NOT be listed, even if they closed one of its issues. The time from the first merge SHALL be derived by the page.

#### Scenario: Pull request assigned later
- **WHEN** a merged pull request is assigned to the milestone on GitHub and the milestone is read again
- **THEN** the list includes it

### Requirement: Unknown and empty pull request lists of a release
For `pull_requests` of a release version, `null` SHALL mean not collected or not known. An empty list SHALL mean that the milestone was read completely and holds no merged pull request. A failed or partial read SHALL NOT give an empty or shortened list.

#### Scenario: Milestone without merged pull requests
- **WHEN** a complete read of the milestone finds no merged pull request
- **THEN** `pull_requests` is an empty list and the page reads `0 PRs merged` without the label `no data yet`

#### Scenario: Incomplete read
- **WHEN** the read of a milestone's pull requests fails or is partial and no complete list is current
- **THEN** `pull_requests` is `null`

### Requirement: Release milestone collection
The background collector SHALL read milestones with read-only `gh` REST calls at most every 10 minutes: one listing of all milestones, then one list read for each matching milestone, for at most 5 milestones per refresh. A completely read milestone SHALL NOT be requested again while its state, issue counts and close time stay the same.

#### Scenario: Unchanged milestone
- **WHEN** a completely read milestone has the same state, issue counts and close time at the next refresh
- **THEN** its pull requests are not requested again

#### Scenario: Changed milestone that cannot be read
- **WHEN** one of these values changed and the new read fails
- **THEN** `pull_requests` is `null` until a read succeeds

### Requirement: Stored release milestones and their coverage
`releases.json` SHALL keep the milestones, and files without the new fields SHALL still load. If the milestone listing fails, the last complete data SHALL stay. The release `coverage` SHALL report `milestones` and `pull_requests` next to `releases` and `attempts`, and they SHALL NOT affect `releases.state`.

#### Scenario: Milestone listing fails
- **WHEN** the listing of milestones fails after a complete read
- **THEN** the last complete data stays and `coverage` reports the failure

### Requirement: Escalated release version
A release version that is not published SHALL be `escalated` while it has a hold or a stall. A hold is an open archive pull request `spec/archive-milestone-N` of its milestone, from the same repository into main, with the label `automation-stopped` or `needs-human-review`. A stall starts when the factory has failed to complete the milestone 5 times in a row. Retries SHALL continue. Labels on task pull requests SHALL NOT escalate a release.

#### Scenario: Held archive pull request
- **WHEN** the open archive pull request of a milestone gets the label `needs-human-review`
- **THEN** the version of that milestone is `escalated`

#### Scenario: Stalled milestone
- **WHEN** the factory fails to complete a milestone for the fifth time in a row
- **THEN** its version is `escalated` and the factory keeps retrying

#### Scenario: No tag yet
- **WHEN** a milestone is escalated before a tag, a release or a workflow run exists
- **THEN** the version takes its name from the milestone title

#### Scenario: Failed publication
- **WHEN** a publication attempt fails and no hold or stall follows it
- **THEN** the version is `failed` and not `escalated`

### Requirement: End of a release escalation
An escalation SHALL end when the release is published, which wins over everything, when the milestone is closed, also by hand, or when a new publication attempt starts, after which the version SHALL follow that attempt. A hold SHALL also end when the label is removed or the archive pull request is merged or closed. A stall SHALL otherwise stay, even if a later retry gets further.

#### Scenario: Label removed
- **WHEN** the hold label is removed from the archive pull request and the version has no stall
- **THEN** the version is no longer `escalated`

#### Scenario: Retry gets further
- **WHEN** a stalled milestone's later retry publishes its archive pull request but does not close the milestone
- **THEN** the version stays `escalated`

#### Scenario: New attempt
- **WHEN** a new publication attempt starts for an escalated version
- **THEN** the version is `in_progress`

### Requirement: Escalation reason and count
The `escalation_reason` of an escalated version SHALL be a short fixed sentence of the factory, never raw GitHub or harness text, and SHALL be absent in other states. `releases.counts.escalated` SHALL be `null` until archive PR holds were checked completely once, and then a number, 0 when no version is escalated. A failed read SHALL keep the last known holds and count.

#### Scenario: Archive PR holds never checked
- **WHEN** release data is available and archive PR holds were never checked completely
- **THEN** `releases.counts.escalated` is `null` and the page reads `no data yet`

#### Scenario: Nothing escalated
- **WHEN** archive PR holds were checked completely and no version is escalated
- **THEN** `releases.counts.escalated` is 0 and the page shows it without the label

#### Scenario: Failed read
- **WHEN** a later read of the open pull requests fails
- **THEN** the known holds and the count stay and `coverage` reports the failure

### Requirement: Release escalation collection
The publication collector SHALL list the open pull requests only while a release milestone is open, one request per 100 pull requests. Stalls SHALL come from the lifecycle reconciler without a request. With `auto_close_milestone` off or in a `--once` run no stall SHALL occur, and holds SHALL still be read.

#### Scenario: No open release milestone
- **WHEN** no release milestone is open
- **THEN** the open pull requests are not listed

### Requirement: Stored release escalations
`releases.json` SHALL keep each escalation with its milestone, title, reason code and time, and files without these fields SHALL still load. The count of consecutive failures SHALL stay in memory and start again after a restart. The release `coverage` SHALL report `escalations` with state, reason, check time and last complete time.

#### Scenario: Restart
- **WHEN** the factory restarts while a version is stalled
- **THEN** the version is still `escalated`

### Requirement: Uncollected data in the status API
The snapshot and the status API SHALL define fields for provider limit windows, paused model groups, escalated releases, release milestones and pull requests, and usage of the last seven days. While a value is not collected or not known, the status API SHALL report `null`, an absent field or an empty list for it and never a zero. Records and state files written before these fields existed SHALL stay readable.

#### Scenario: Limits never read
- **WHEN** no provider limit has been collected
- **THEN** `provider_limits` is an empty list

#### Scenario: Older state file
- **WHEN** the factory reads a `state.json` without paused model groups
- **THEN** it accepts the file and treats each pause as covering the whole provider

### Requirement: Uncollected data on the page
The page SHALL draw a value that the factory does not collect yet, and an escalated count without a value, as zero with the visible label `no data yet`. A release card SHALL show the label without a zero for a milestone or pull request list without a value. These labels SHALL apply only to provider limit windows, escalated releases, release milestones and pull requests, and their derived values. Metrics that the factory measures SHALL keep distinguishing unknown values from measured zeros.

#### Scenario: Limits never read
- **WHEN** no provider limit has been collected
- **THEN** the rows of the configured providers show 0% with the label `no data yet`, without a projection or a warning

#### Scenario: Measured zero
- **WHEN** a provider reports a window that is 0% used
- **THEN** the page shows 0% without the label

#### Scenario: Window missing from a reading
- **WHEN** a provider's reading contains only a weekly window
- **THEN** its row draws no five-hour window, also not as 0% with `no data yet`

#### Scenario: Measured metrics stay strict
- **WHEN** no step reports a cost
- **THEN** the cost reads as unknown and never as zero or `no data yet`

### Requirement: Slots on a narrow screen
On screens up to 700 CSS pixels wide, a busy slot SHALL show only the task link, title, status, elapsed time, PR link when available and reason and next attempt while waiting. Coding tasks without a PR SHALL say so. Each free slot SHALL retain its own number, status and sentence. The task page SHALL include the card facts, the wait and when the PR started waiting for merge.

#### Scenario: Pull request links on narrow cards
- **WHEN** a busy slot or waiting PR card has a pull request on a screen up to 700 CSS pixels wide
- **THEN** a short `PR #<number>` link immediately after the task link SHALL open the PR, omit its status and offer a tap area at least 44 CSS pixels high
- **AND** a waiting PR card with a name in place of an issue number SHALL put the link below the name and keep its status at the right end of the first line

#### Scenario: Slot on a phone
- **WHEN** the dashboard is 390 CSS pixels wide with one waiting slot that has a pull request and two free slots
- **THEN** the waiting slot shows its task link, pull request link, title, status, elapsed time, reason and next attempt, each free slot has its own entry and the rail is on the task page

### Requirement: Read-only dashboard controls
Both views SHALL stay read-only, limiting controls to local filtering, sorting, expansion of Usage and task page details, navigation, copying and theme switching. Choosing a tab, page or trend metric counts as navigation. Copying a log path SHALL copy the full path, work without a secure context, report success only after the browser copied it and otherwise show and select the full path.

#### Scenario: Copy a log path over plain HTTP
- **WHEN** the user presses Copy path on a page without access to the clipboard API
- **THEN** the full recorded path is copied without a request, or is shown and selected for manual copying when the browser refuses

#### Scenario: Controls of a saved report
- **WHEN** the user filters, sorts, expands task page details, or switches the theme in a saved report
- **THEN** only the view in that browser changes and no request is sent

### Requirement: Compact History task rows
Open and finished task rows in History SHALL NOT expand. Each row SHALL link the task number and title to the task page as one keyboard stop and omit that link when there is no cycle. It SHALL keep inferred outcomes visible, show status as a chip alone and omit run counts.

#### Scenario: Task titles in History
- **WHEN** a task has a `[Task]: `, `[Feature]: ` or `[Bug]: ` issue template prefix
- **THEN** History SHALL omit the prefix unless it is the entire title
- **AND** Now and the status API SHALL keep the original title

#### Scenario: Task row layout
- **WHEN** History lists tasks
- **THEN** desktop rows SHALL use the columns Task, Stage, Status, Provider, PR, Started, Duration and Cost
- **AND** narrow rows SHALL show the number with the status, the title and one line of facts ending with the PR when available, without horizontal page scrolling and with links at least 44 CSS pixels high

#### Scenario: Time and cost precision
- **WHEN** a task row presents a start time or cost
- **THEN** it SHALL show short values with the full time and amount in tooltips
- **AND** only the cost tooltip and task page SHALL show coverage for a completely measured cost

#### Scenario: Open a task from its row
- **WHEN** a user follows the number or title of a row and goes back
- **THEN** the task page opens and History returns with its page, filter, sorting, scroll position and focus

#### Scenario: Issue template prefix
- **WHEN** one task is titled `[Task]: Cache labels` and another `[WIP] Cache labels`
- **THEN** the list shows `Cache labels` and `[WIP] Cache labels`

#### Scenario: Cost in a task row
- **WHEN** one finished task has a cost measured on 4 of 4 steps and another on 2 of 4
- **THEN** the first row shows the short cost alone and the second marks it as partial with 2 of 4 measured

### Requirement: Compact amounts and token counts
Compact amounts SHALL not turn a non-zero cost into zero. Token counts from one thousand SHALL be shortened to three significant digits with K, M or B and SHALL offer the exact number in a tooltip. The trend, the usage breakdown and History task rows SHALL show a short cost with the full amount in a tooltip. A full cost amount, in a tooltip or in the Usage details, SHALL have four decimal places and SHALL not turn a smaller non-zero sum into zero. The status API SHALL report exact numbers.

#### Scenario: Very small cost
- **WHEN** a day cost less than one cent but more than zero
- **THEN** its compact amount reads as less than one cent

#### Scenario: Large token count
- **WHEN** a provider used 270768051 input tokens
- **THEN** the count reads 271M and its tooltip reads 270,768,051

### Requirement: Default tabs and trend metric
History SHALL offer Tasks and Release outcomes tabs with Tasks selected by default. Usage SHALL offer Provider, Model and Role tabs with Provider selected by default, and a trend switch between cost and tokens with cost selected by default.

#### Scenario: First visit
- **WHEN** the user opens History and then Usage without an earlier choice
- **THEN** History shows Tasks, and Usage shows the Provider tab, the cost trend and a closed details block

### Requirement: Stopping factory
The live dashboard SHALL stay available while the factory drains. It SHALL show with a word that the factory is stopping, since when, and which slots and work outside the slots are still working.

#### Scenario: Two agents are still running
- **WHEN** the first signal arrives while two of three slots are working
- **THEN** the page shows the stopping state with its start time and the two working slots without a manual reload

#### Scenario: Drain ends
- **WHEN** the last worker stops
- **THEN** the offline report shows the stopped factory and the outcome of each finished step
