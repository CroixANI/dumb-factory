# release-publication Specification

## Purpose

Define how the repository publishes verified binaries and resumes an interrupted release.

## Requirements

### Requirement: Publish only the verified commit
The release workflow SHALL require full CI for the event commit, build that commit and require the remote release tag to resolve to it before publication.

#### Scenario: Release milestone closes with no open issues
- **WHEN** the milestone names a valid version and both tag and release are absent
- **THEN** the workflow creates an annotated tag at the verified commit and publishes the release

#### Scenario: Existing tag or tag push
- **WHEN** a milestone retry or tag push finds a lightweight or annotated tag for the verified commit
- **THEN** publication uses that tag without writing it

#### Scenario: Conflicting or uncertain state
- **WHEN** the remote tag points elsewhere, a pushed tag disappeared, or the remote state cannot be established
- **THEN** the workflow fails without moving or recreating a tag or publishing under an unverified commit

### Requirement: Resume interrupted publication
The workflow SHALL serialize publication per tag and preserve existing uploads, release notes and prerelease status on retries.

#### Scenario: Tag exists but publication stopped
- **WHEN** the matching release is missing, a workflow draft, or missing expected files
- **THEN** a retry finishes publication with the five versioned platform binaries and SHA256SUMS.txt, uploading only missing files once existing uploads agree with the verified build

#### Scenario: Complete release
- **WHEN** a published release already contains all six expected uploads
- **THEN** the workflow leaves it unchanged

#### Scenario: Conflicting assets or releases
- **WHEN** a partial release contains conflicting bytes or multiple releases claim the tag
- **THEN** the workflow fails without replacing assets or publishing a draft

#### Scenario: Draft visibility lags behind creation
- **WHEN** a draft creation attempt returns and a valid release listing omits the tag
- **THEN** the publisher SHALL retry only the read with bounded backoff, without repeating creation
- **AND** it SHALL verify the remote tag again before uploading and stop on invalid or conflicting data, a moved tag or exhausted retries

### Requirement: Identify publication attempts before execution
The release workflow SHALL set run-name before any job starts using the prefix `Release | ` followed by the triggering milestone title or pushed tag name. This marker SHALL preserve existing publication triggers, permissions and verification rules.

#### Scenario: Early milestone failure
- **WHEN** closing milestone `release/0.0.10 Factory Panel` triggers a run that fails during preparation
- **THEN** its display title is `Release | release/0.0.10 Factory Panel` even though no release was published

#### Scenario: Tag retry
- **WHEN** pushing tag `release/0.0.10` triggers publication
- **THEN** the display title is `Release | release/0.0.10`
