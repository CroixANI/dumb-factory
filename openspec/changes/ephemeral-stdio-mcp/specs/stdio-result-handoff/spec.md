# Spec Delta

## Purpose

Give each issue coder one typed local channel for returning a result independently of its progress stream and transcript.

## ADDED Requirements

### Requirement: Protocol-only child mode
The binary SHALL serve newline-delimited UTF-8 JSON-RPC 2.0 on stdio for `dumb-factory mcp --issue <N>` without starting the orchestrator, acquiring its repository lock, running setup, contacting GitHub or binding a port. All diagnostics MUST go to stderr.

#### Scenario: Initialize and discover
- **WHEN** a configured child receives `initialize`, `notifications/initialized`, `ping` and `tools/list`
- **THEN** it negotiates a supported MCP revision, advertises tools, answers ping and lists only `submit_result` with its input schema
- **AND** responses preserve request IDs and notifications produce no response

#### Scenario: Invalid traffic and termination
- **WHEN** malformed JSON, unknown methods, out-of-order calls or oversized input arrive
- **THEN** stdout contains only valid protocol responses and no invalid call creates a result
- **AND** EOF or cancellation ends the child without an orphan listener

#### Scenario: Missing invocation context
- **WHEN** the issue number is invalid or the absolute worktree and invocation context are missing or inconsistent
- **THEN** the child fails before writing files, with no usage text or startup logs on stdout

### Requirement: Single typed submission
The child SHALL accept one valid `tools/call` for `submit_result` per invocation and atomically publish a private `.dumb-factory-result.json` directly inside `DUMB_FACTORY_WORKTREE`. The client cannot choose a destination or supply host metadata.

#### Scenario: Local success
- **WHEN** the coder submits `{"status":"success","prUrl":null,"branch":"feat/issue-7","summary":"Checks passed"}`
- **THEN** the child acknowledges only after a complete invocation-bound record and its matching private receipt outside the checkout are visible
- **AND** a duplicate call cannot replace that record

#### Scenario: Bad arguments
- **WHEN** the call omits status, prUrl or a nonblank summary, uses an invalid type or status, or supplies an unknown field
- **THEN** the call fails without a write and the client may correct it before the first successful submission

### Requirement: Ephemeral MCP configuration
The host SHALL scope MCP configuration to the invocation using the existing authenticated CLI. It MUST NOT modify global settings, initiate authentication, persist tool approvals or widen sandbox permissions.

#### Scenario: Claude configuration
- **WHEN** an issue coder uses Claude
- **THEN** the host supplies a private unique JSON file via `--mcp-config <path> --strict-mcp-config` and authorizes only the new submission tool in addition to the existing tool set

#### Scenario: Antigravity configuration
- **WHEN** an issue coder uses agy
- **THEN** the host installs a unique server entry in the disposable workspace's `.agents/mcp_config.json` and retains sandbox mode
- **AND** inability to discover or invoke the tool never triggers a global settings edit or interactive prompt

#### Scenario: Existing or unsafe paths
- **WHEN** a reserved path is occupied, a parent redirects outside the worktree or the host cannot establish ownership
- **THEN** preparation fails without overwriting existing files or following the redirect

#### Scenario: Result integrity
- **WHEN** a result is stale, foreign, truncated, too large, redirected, missing its matching receipt, or a reserved artifact enters a proposed commit
- **THEN** the host refuses publication and records a local diagnostic without exposing raw output
