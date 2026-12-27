# Spec Delta

## Purpose

Defines how the hub publishes read-only fleet data to a site owned by the operator, what it may contain, and how publishing fails without affecting local work.

## ADDED Requirements

### Requirement: Optional remote output
The hub SHALL publish only when both a site URL and a credentials file are configured. It SHALL support the local page, publishing, or both at once. Factories SHALL need no setting for publishing.

#### Scenario: Publishing only
- **WHEN** the operator starts the hub with a site URL and credentials but without `--ui`
- **THEN** the hub publishes and opens no local port

#### Scenario: Both outputs
- **WHEN** the operator configures the local address and the site
- **THEN** both show the same fleet

#### Scenario: Incomplete configuration
- **WHEN** only one of the two publishing settings is given, or no output is configured
- **THEN** the hub exits with code `2` before it sends anything

### Requirement: One-way data flow
The hub SHALL open all connections itself. It SHALL use only the status code of a response and an optional retry delay. No response SHALL change a factory, a file or the hub configuration.

#### Scenario: Response with instructions
- **WHEN** the site answers with a body, a redirect or unknown headers
- **THEN** the hub ignores the body and headers, does not follow the redirect and treats it as a failure

### Requirement: Published content
Published data SHALL contain only explicitly allowed fields. It SHALL NOT contain local folders, log paths, progress notes, run summaries, raw error text, transcripts, prompts or credentials.

#### Scenario: Paths in free text
- **WHEN** a failed run records an error message with a local path
- **THEN** the published page shows the failure cause code without the message and the path

#### Scenario: New dashboard field
- **WHEN** a later version adds a field to the dashboard data without allowing it for publishing
- **THEN** published pages do not contain it

### Requirement: Credentials
The hub SHALL read credentials only from a file, send them only over HTTPS to the configured site and never write them to a log, page or state file. On systems with Unix permissions it SHALL refuse a file that other users can read.

#### Scenario: Readable by others
- **WHEN** the credentials file has permissions `0644`
- **THEN** the hub names the problem, sends nothing and exits with code `2`

#### Scenario: Unencrypted address
- **WHEN** the site URL uses `http` and is not a loopback address
- **THEN** the hub refuses to start

### Requirement: Versioned protocol
The publishing protocol SHALL have its own version and SHALL NOT depend on the format of the local status API. Changes within a version SHALL be backward compatible.

#### Scenario: Local format changes
- **WHEN** the local status API gains or changes a field
- **THEN** requests to the site stay the same

#### Scenario: Version not supported
- **WHEN** the site rejects the protocol version
- **THEN** the hub reports that the site or the hub needs an update and keeps the local output running

### Requirement: Freshness
The hub SHALL publish changes at most every 10 seconds for the status and every 30 seconds for each page, and SHALL confirm an unchanged fleet every 60 seconds. The protocol SHALL let the site tell a stopped factory from a server that no longer reports.

#### Scenario: Idle fleet
- **WHEN** nothing changes for an hour
- **THEN** the hub sends one status each minute and no pages

#### Scenario: Server offline
- **WHEN** the machine loses its connection
- **THEN** the site can tell from the age of the last status that the server is silent

#### Scenario: Removed repository
- **WHEN** a repository disappears from the hub
- **THEN** the next status no longer lists it

### Requirement: Failure isolation
A slow, unavailable or rejecting site SHALL NOT delay factories or the local page. The hub SHALL retry with growing delays up to 5 minutes, send current data instead of a backlog and log one warning per failure streak.

#### Scenario: Site unavailable for a day
- **WHEN** the site returns after a day
- **THEN** the hub sends the current state once and does not replay older states

#### Scenario: Revoked credential
- **WHEN** the site answers `401` or `403`
- **THEN** the hub reports rejected credentials without printing them and the local page keeps working

#### Scenario: Second publishing hub
- **WHEN** the same user starts a second hub with publishing enabled
- **THEN** the second hub reports the conflict and exits with code `1`

### Requirement: Incompatible repository data
When the hub cannot render the stored data of a repository, it SHALL keep publishing the repository's state and mark its page as unavailable with the reason.

#### Scenario: Newer factory
- **WHEN** a factory writes a snapshot version that the hub does not support
- **THEN** the overview still shows the repository and its page says that the hub needs an update
