# Spec Delta

## MODIFIED Requirements

### Requirement: Multi-harness headless coder adapters
The system SHALL support headless Claude, Antigravity and Codex coders, enforce the structured coder contract and preserve private stdout/stderr transcripts. Claude and agy SHALL use MCP for issue implementation, review fixes and issue conflict repairs. Codex and archive workflows SHALL retain their existing result transports.

#### Scenario: Claude coder invocation
- **WHEN** an issue coder resolves to Claude, including the legacy string configuration
- **THEN** it uses print mode with `--output-format stream-json --verbose`, strict invocation-scoped MCP settings, existing edit permissions, allowed tools, the 200-turn limit and configured model and effort
- **AND** the host reads progress and execution status from the stream and accepts the issue payload exclusively through MCP

#### Scenario: Antigravity (`agy`) coder invocation
- **WHEN** the issue coder resolves to Antigravity or agy
- **THEN** it uses print mode with workspace MCP configuration, `--output-format stream-json --mode accept-edits --sandbox` and configured model and effort
- **AND** the host preserves the prompt across argument-size limits and checks the terminal event for errors and denied actions

#### Scenario: Codex coder invocation
- **WHEN** the coder resolves to Codex
- **THEN** it retains ephemeral workspace-write execution, the temporary strict schema, output file and cleanup, with no MCP configuration from this change

#### Scenario: Unsupported coder provider fails fast
- **WHEN** the provider is unknown
- **THEN** the host rejects it before starting a subprocess

#### Scenario: Other workflow roles
- **WHEN** the factory invokes a reviewer, archive coder or archive conflict repair
- **THEN** it preserves that workflow's output contract and gives it no issue submission tool

### Requirement: Consistent coder results across workflows
The host SHALL preserve the configured provider and validate the selected transport before acting. An MCP submission is necessary but insufficient for success. Provider failure, cancellation, timeout or failed validation MUST prevent publication even after a submission.

#### Scenario: Failed envelope or incomplete coder response
- **WHEN** an error envelope contains success data or a required status, prUrl or summary field is absent or invalid
- **THEN** the host rejects the response without publishing and retains diagnostics locally

#### Scenario: Local implementation awaiting host publication
- **WHEN** a valid success payload contains an explicit null prUrl and execution succeeded
- **THEN** the host proceeds to local branch verification for publication after removing temporary artifacts

#### Scenario: Missing submission or failed work
- **WHEN** an MCP coder exits zero without submitting, or submits `failed` even though stdout claims success
- **THEN** the host reports a missing result or failed work respectively, without scraping a replacement payload, publishing or replaying the invocation automatically as a transport fallback

#### Scenario: Confirmed quota failure
- **WHEN** a failed invocation reports a verified provider quota diagnostic, including agy exit code 3 with a matching diagnostic
- **THEN** the host discards any submission and routes the failure to the shared provider pause policy before generic missing-result handling
- **AND** continuous mode preserves the logical step and retries on the same provider with a fresh invocation after recovery, while `--once` fails without waiting

#### Scenario: Ambiguous exit code
- **WHEN** agy returns code 3 without reliable quota evidence or a successful response quotes quota text
- **THEN** the host treats an unexplained nonzero exit as a failure and neither case pauses the provider
