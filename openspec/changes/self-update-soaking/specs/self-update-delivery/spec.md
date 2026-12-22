# Spec Delta

## Purpose

Define read-only release notifications and checksum-verified installation under operator control.

## ADDED Requirements

### Requirement: Compatible release selection
The factory SHALL expose its build version via `--version` and select only newer, published, non-prerelease versions within the same SemVer major for notices and installation. It SHALL support `update.channel` values `manual` (default), `latest` and `stable`.

#### Scenario: Newest compatible release
- **WHEN** a factory running 1.2.0 checks the default or latest channel with releases 1.3.1, 1.4.0-rc.1 and 2.0.0
- **THEN** it selects 1.3.1

#### Scenario: Stable release waiting period
- **WHEN** the stable channel uses the default 30-day `soak_days` and 1.3.0 is 10 days old while 1.2.4 is 45 days old with no later patch
- **THEN** a factory running 1.2.0 selects 1.2.4

#### Scenario: Recent hotfix
- **WHEN** 1.2.5 was published yesterday under that stable policy
- **THEN** the selector withholds the 1.2 line until the waiting period passes

### Requirement: Read-only release notices
The factory SHALL check release metadata periodically when idle, at most once per `update.check_interval_hours` (default 24). For every channel, background checks and `dumb-factory update --check` SHALL NOT download release assets, modify the executable, stop or restart the factory, or require a supervisor.

#### Scenario: Eligible release found
- **WHEN** a background check finds an eligible release
- **THEN** the static and live dashboards show the running version, candidate version and GitHub release link without an installation control
- **AND** the factory logs availability and continues processing work

#### Scenario: No update remains
- **WHEN** a successful check finds no eligible release
- **THEN** both dashboards clear any previous update notice

#### Scenario: Metadata unavailable
- **WHEN** a periodic request fails
- **THEN** the factory reports the failure and continues normal dispatch

#### Scenario: Explicit check
- **WHEN** the operator runs `dumb-factory update --check`
- **THEN** the CLI reports the selection result without installing anything

### Requirement: Manual verified installation
Only an explicit `dumb-factory update` SHALL install an eligible binary. The command SHALL verify the platform asset against the matching entry in `SHA256SUMS.txt` before replacement and leave startup to the operator.

#### Scenario: Verified installation
- **WHEN** the operator runs the installation command and the checksum matches
- **THEN** the command replaces the executable atomically and reports the installed version and manual startup instructions without launching the factory

#### Scenario: Missing or mismatched checksum
- **WHEN** the expected checksum is missing or differs from the computed SHA-256 digest
- **THEN** the command removes temporary downloads, returns an error and leaves the installed executable untouched
