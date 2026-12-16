# Spec Delta

## Purpose

Defines safe, SHA-256-verified self-update delivery for headless `dumb-factory` deployments with Major-version breaking-change protection and configurable `manual`, `latest`, and `stable` (release-soaking) update channels.

## ADDED Requirements

### Requirement: SemVer eligibility and Major-version breaking-change guard
The system SHALL embed its semantic version at build time (`--version`) and SHALL never automatically upgrade across a Major version boundary (`X.*.*` -> `(X+1).*.*`) or install prerelease versions automatically.

#### Scenario: Compatible minor/patch update selected
- **WHEN** the running binary is `1.2.0` and release `1.3.1` is published
- **THEN** the updater considers `1.3.1` eligible under compatible update channels

#### Scenario: Breaking Major version update is blocked from auto-install
- **WHEN** the running binary is `1.3.1` and release `2.0.0` is published
- **THEN** the updater logs a notice that a breaking Major release `2.0.0` is available and refuses to auto-install it

#### Scenario: Pre-release versions are ignored by automatic updates
- **WHEN** release `1.4.0-rc.1` is published
- **THEN** automatic update selection skips `1.4.0-rc.1`

### Requirement: Update channels and release soaking (`stable`)
The system SHALL support `update.channel` values `"manual"` (default), `"latest"`, and `"stable"` (with configurable `update.soak_days`, default `30`).

#### Scenario: Manual channel notifies without modifying binary
- **WHEN** `update.channel` is `"manual"` (or omitted) and a newer compatible release exists
- **THEN** periodic checks log that an update is available and do not download or replace the binary

#### Scenario: Stable channel enforces soaking age without recent hotfixes
- **WHEN** `update.channel` is `"stable"` with `soak_days: 30` and release `1.3.0` was published 10 days ago while `1.2.4` was published 45 days ago (and no `1.2.5` hotfix followed `1.2.4`)
- **THEN** the updater skips unsoaked `1.3.0` and selects soaked `1.2.4` (or does nothing if already on `1.2.4`)

#### Scenario: Latest channel selects newest compatible non-prerelease
- **WHEN** `update.channel` is `"latest"` and `1.3.0` was published today
- **THEN** the updater selects `1.3.0` immediately

### Requirement: Cryptographic SHA-256 verification and atomic idle-only install
The system SHALL verify the downloaded binary against the release's `SHA256SUMS.txt` before replacing the executable and SHALL perform automatic updates only when zero worker slots are active.

#### Scenario: Checksum mismatch aborts update cleanly
- **WHEN** the SHA-256 digest of the downloaded binary does not match the entry in `SHA256SUMS.txt`
- **THEN** the updater deletes the temporary download, returns an error, and leaves the existing executable untouched

#### Scenario: Idle-only automatic replacement
- **WHEN** a periodic update check finds an eligible release while worker slots are busy
- **THEN** the updater defers installation until `len(active) == 0`, atomically replaces the binary on disk, and exits cleanly (or logs restart instructions) so no in-flight worktree or coder subprocess is interrupted
