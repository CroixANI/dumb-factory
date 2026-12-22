# Spec Delta

## ADDED Requirements

### Requirement: Independent coder and reviewer handoff
An MCP reviewer MUST NOT alter the configured coder, fix, conflict repair or archive result transport. The submission server SHALL expose submit_result only for an explicitly assigned coder attempt.

#### Scenario: Mixed transports
- **WHEN** a headless coder receives changes from an MCP reviewer
- **THEN** the coder retains its existing schema, stream and publication checks without inheriting the reviewer tool or its configuration

#### Scenario: Typed coder contract
- **WHEN** an isolated coder child receives submit_result
- **THEN** it requires success or failed status, explicit nullable prUrl and a nonblank summary, permits the existing nullable branch, prTitle and prBody fields and rejects unknown fields
- **AND** it exposes no review tool and cannot publish a PR itself
