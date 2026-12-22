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
