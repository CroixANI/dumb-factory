# Spec Delta

## Purpose

Defines a self-contained embedded HTML dashboard (`go:embed`) that presents active slot progress, past run logs and PR links, and cost/token/duration analytics both as an automatically updated static `dashboard.html` file and optionally over HTTP via `--ui`.

## ADDED Requirements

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
