# multi-harness-coder Specification

## Purpose

Defines symmetric multi-harness execution for the coding role so `dumb-factory` can run `claude`, `antigravity` (`agy`), or `codex` interchangeably as the headless coder alongside any supported reviewer.

## Requirements

### Requirement: Multi-harness headless coder adapters
The system SHALL support `claude`, `antigravity` (`agy`), and `codex` as headless coder providers in `SubprocessCoder`, enforcing the structured coder JSON schema and saving full stdout/stderr transcripts to `log_dir`.

#### Scenario: Claude coder invocation
- **WHEN** `coder.provider` resolves to `claude` (including legacy string `"coder": "claude"`)
- **THEN** `SubprocessCoder` invokes `claude -p --output-format stream-json --verbose --json-schema <coderSchema> --permission-mode acceptEdits --allowedTools <tools> --max-turns 200` (plus `--model` and `--effort` when configured) with the prompt on stdin
- **AND** the factory uses the default tools `Read,Edit,Write,Glob,Grep,Bash(git *),Bash(gh *),Bash(go *),Bash(gofmt *),Bash(golangci-lint *)`. The built-in workflow delegates pushes and PR creation to the host

#### Scenario: Antigravity (`agy`) coder invocation
- **WHEN** `coder.provider` resolves to `antigravity` (including the `agy` alias)
- **THEN** `SubprocessCoder` invokes `agy --output-format stream-json --json-schema <coderSchema> --mode accept-edits --sandbox` (plus `--model` and `--effort` when configured)
- **AND** for prompts up to 120 KiB (12 KiB on Windows) it passes the entire prompt as one `-p=<prompt>` argument
- **AND** for larger prompts it uses `--input-format stream-json -p=` in place of `-p=<prompt>` and sends one newline-terminated JSON user event (`{"event":"user","message":{"content":"<complete prompt>"}}`) on stdin

#### Scenario: Codex coder invocation
- **WHEN** `coder.provider` resolves to `codex`
- **THEN** `SubprocessCoder` writes the strict coder JSON schema to a temporary file, runs `codex exec --json -s workspace-write --ephemeral --output-schema <schemaFile> -o <outFile> -C <workDir> -` (plus `--model` and `-c model_reasoning_effort="<level>"` independently when configured) with the prompt on stdin, reads the final result exclusively from `<outFile>`, and removes temporary files via `defer`
- **AND** stdout JSONL provides progress and input/output token usage from `turn.completed`. A `turn.failed` event or a missing, empty, oversized or invalid final output file fails the run

#### Scenario: Opt-in Codex host commit
- **WHEN** `codex_host_commit` is enabled for Codex implementation, review fixes or archival
- **THEN** the host prepares a dedicated branch or uses the verified fix branch before dispatch and keeps the workspace-write sandbox
- **AND** only a successful output file with the exact branch, null PR URL and explicit file list permits a commit after checking registration, repository, branch, head, index and changed paths
- **AND** failed, ambiguous or stale edits cannot authorize publication

#### Scenario: Unsupported coder provider fails fast
- **WHEN** `coder.provider` is set to an unknown provider name
- **THEN** `SubprocessCoder.Run` returns a clear error naming the unsupported provider without spawning a broken subprocess

### Requirement: Consistent coder results across workflows
The host SHALL use the configured provider for implementation, review fixes and archival and validate direct, structured and nested JSON before acting.

#### Scenario: Failed envelope or incomplete coder response
- **WHEN** an error envelope contains success data or a required status, prUrl or summary field is absent or invalid
- **THEN** the host rejects the response without publishing and retains diagnostics locally

#### Scenario: Local implementation awaiting host publication
- **WHEN** a valid success payload contains an explicit null prUrl
- **THEN** the host proceeds to local branch verification for publication

### Requirement: Claude and Antigravity streamed coder results
For Claude and Antigravity invocations that return their structured payload on stdout, the host SHALL select the payload from the result record when stream events are present. Intermediate records supply progress.

#### Scenario: Stream result validation and usage
- **WHEN** the host processes a Claude or Antigravity stream carrying the coder result
- **THEN** it requires one `type=result` envelope from Claude or one terminal `event=result` with a successful nested `result` and no denied actions from Antigravity
- **AND** missing, duplicate or invalid results fail the run. The host reads token usage, turn count and cost from these results when reported and leaves missing metrics unknown

#### Scenario: Legacy output compatibility
- **WHEN** a Claude or inline Antigravity invocation returns a legacy single JSON payload without stream events
- **THEN** the host may parse it as a bounded legacy result

### Requirement: Independent coder and reviewer handoff
An MCP reviewer MUST NOT alter the configured coder, fix, conflict repair or archive result transport. The submission server SHALL expose submit_result only for an explicitly assigned coder attempt.

#### Scenario: Mixed transports
- **WHEN** a headless coder receives changes from an MCP reviewer
- **THEN** the coder retains its existing schema, stream and publication checks without inheriting the reviewer tool or its configuration

#### Scenario: Typed coder contract
- **WHEN** an isolated coder child receives submit_result
- **THEN** it requires success or failed status, explicit nullable prUrl and a nonblank summary, permits the existing nullable branch, prTitle and prBody fields and rejects unknown fields
- **AND** it exposes no review tool and cannot publish a PR itself
