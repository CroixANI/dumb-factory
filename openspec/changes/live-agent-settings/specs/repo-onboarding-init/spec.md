# Spec Delta

## MODIFIED Requirements

### Requirement: Optional issue labels for coder model and effort
The host SHALL support independent `model:<name>` and `effort:<level>` GitHub issue labels when a local allowlist is configured. It SHALL restrict overrides to approved pairs for the configured coder provider and preserve all other worker settings. The allowlist SHALL apply to the coder provider of the startup configuration, also after a [live change](../live-agent-settings/spec.md).

#### Scenario: Existing configuration or unlabeled issue
- **WHEN** label overrides are disabled or neither label is present
- **THEN** the coder uses its current settings, which are the configured defaults unless the operator changed them, including any omitted CLI options, and unrelated labels have no effect on model or effort

#### Scenario: Only one field changes
- **WHEN** the default is `sonnet` with `high` effort and an issue requests only `effort:medium` or only `model:opus`
- **THEN** the respective approved result is `sonnet` with `medium` effort or `opus` with `high` effort

#### Scenario: Two slots and subsequent attempts
- **WHEN** one issue requests an approved `model:haiku` and `effort:low` while a second issue has no overrides
- **THEN** the first assignment retains that pair across implementation, retries, quota recovery, review fixes and conflict repairs even if labels change mid-run
- **AND** the second issue, reviewer and archive worker retain their own settings
- **AND** telemetry and the dashboard show each attempt's effective model and effort, identifying CLI defaults when unspecified

#### Scenario: Invalid request
- **WHEN** overrides are enabled and a field has multiple distinct values, an empty or unknown value, or the resolved pair is disallowed
- **THEN** the host skips that issue before coder invocation, identifies the issue and invalid setting, and continues processing other eligible work
- **AND** corrected labels can take effect on a subsequent selection

#### Scenario: Live change during a labelled assignment
- **WHEN** the operator switches the coder while an assignment uses settings from an issue label
- **THEN** that assignment keeps its provider, binary, transport, model and effort until it ends, also while it waits for a quota
- **AND** assignments without these labels use the changed settings at their next attempt

#### Scenario: New labelled issue after a live change
- **WHEN** an issue requests only `effort:medium` after the operator changed the coder model
- **THEN** the changed model with `medium` must be an approved pair, otherwise the host skips the issue with a reason

#### Scenario: Labelled issue with another provider
- **WHEN** the current coder provider differs from the provider of the startup configuration
- **THEN** the host skips issues with these labels, names the provider mismatch and never ignores the label
