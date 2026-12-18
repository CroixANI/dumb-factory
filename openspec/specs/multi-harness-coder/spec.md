# multi-harness-coder Specification

## Purpose

Defines symmetric multi-harness execution for the coding role so `dumb-factory` can run `claude`, `antigravity` (`agy`), or `codex` interchangeably as the headless coder alongside any supported reviewer.

## Requirements

### Requirement: Multi-harness headless coder adapters
The system SHALL support `claude`, `antigravity` (`agy`), and `codex` as headless coder providers in `SubprocessCoder`, enforcing the structured coder JSON schema and saving full stdout/stderr transcripts to `log_dir`.

#### Scenario: Claude coder invocation
- **WHEN** `coder.provider` resolves to `claude` (including legacy string `"coder": "claude"`)
- **THEN** `SubprocessCoder` invokes `claude -p --output-format json --json-schema <coderSchema> --permission-mode acceptEdits --allowedTools <tools> --max-turns 200` (plus `--model` and `--effort` when configured)

#### Scenario: Antigravity (`agy`) coder invocation
- **WHEN** `coder.provider` resolves to `antigravity` or `agy`
- **THEN** `SubprocessCoder` invokes `agy -p=<prompt> --output-format json --json-schema <coderSchema> --mode accept-edits --sandbox` (plus `--model` and `--effort` when configured) with the entire prompt in one argument

#### Scenario: Codex coder invocation
- **WHEN** `coder.provider` resolves to `codex`
- **THEN** `SubprocessCoder` writes the coder JSON schema to a temporary file, runs `codex exec --json -s workspace-write --ephemeral --output-schema <schemaFile> -o <outFile> -C <workDir> -` (plus `--model` and `-c model_reasoning_effort="<level>"` independently when configured), parses `CoderResult` from `<outFile>` (falling back to stdout), and removes temporary files via `defer`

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
