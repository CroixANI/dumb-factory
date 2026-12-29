# multi-harness-coder Specification

## Purpose

Defines symmetric multi-harness execution for the coding role so `dumb-factory` can run `claude`, `antigravity` (`agy`), or `codex` interchangeably as the headless coder alongside any supported reviewer.

## Requirements

### Requirement: Multi-harness headless coder adapters
The system SHALL support `claude`, `antigravity` (`agy`), and `codex` as headless coder providers in `SubprocessCoder`, enforcing the structured coder JSON schema and saving full stdout/stderr transcripts to `log_dir`.

#### Scenario: Claude coder invocation
- **WHEN** `coder.provider` resolves to `claude` (including legacy string `"coder": "claude"`)
- **THEN** `SubprocessCoder` invokes `claude -p --output-format stream-json --verbose --json-schema <coderSchema> --permission-mode acceptEdits --allowedTools <tools> --max-turns 200` (plus `--model` and `--effort` when configured) with the prompt on stdin
- **AND** for host-managed edits the default tools permit file editing, Git inspection and project checks. The host excludes direct Git staging, committing, branch switching, merging and pushing from Claude's tools. Conflict repair uses the same edit-only permissions.

#### Scenario: Antigravity (`agy`) coder invocation
- **WHEN** `coder.provider` resolves to `antigravity` (including the `agy` alias)
- **THEN** `SubprocessCoder` invokes `agy --output-format stream-json --json-schema <coderSchema> --mode accept-edits --sandbox` (plus `--model` and `--effort` when configured)
- **AND** for prompts up to 120 KiB (12 KiB on Windows) it passes the entire prompt as one `-p=<prompt>` argument
- **AND** for larger prompts it uses `--input-format stream-json -p=` in place of `-p=<prompt>` and sends one newline-terminated JSON user event (`{"event":"user","message":{"content":"<complete prompt>"}}`) on stdin

#### Scenario: Codex coder invocation
- **WHEN** `coder.provider` resolves to `codex`
- **THEN** `SubprocessCoder` writes the strict coder JSON schema to a temporary file, runs `codex exec --json -s workspace-write --ephemeral --output-schema <schemaFile> -o <outFile> -C <workDir> -` (plus `--model` and `-c model_reasoning_effort="<level>"` independently when configured) with the prompt on stdin, reads the final result exclusively from `<outFile>`, and removes temporary files via `defer`
- **AND** stdout JSONL provides progress and input/output token usage from `turn.completed`. A `turn.failed` event or a missing, empty, oversized or invalid final output file fails the run

#### Scenario: Host-managed edits across providers
- **WHEN** Claude, Antigravity or Codex implements an issue, fixes review or CI findings, resumes a fix or archives a milestone
- **THEN** the host SHALL prepare the branch or reuse the verified fix branch and require an edit result regardless of legacy `codex_host_commit` values
- **AND** only a successful terminal payload with the exact branch, null PR URL and explicit file list permits a commit after checking registration, repository, branch, head, index and changed paths
- **AND** a quota retry reuses the pinned branch and retains unstaged edits, while stale or ambiguous results cannot authorize publication

#### Scenario: Conflict merge
- **WHEN** the coder repairs a Git merge conflict
- **THEN** the host SHALL start a non-committing merge of the verified base SHA in the registered worktree and record the index and unmerged paths
- **AND** the host SHALL wait for provider admission before starting the merge and abort a failed preparation only after verifying that the host merge remains untouched
- **AND** the coder SHALL resolve only those files and run required checks without writing Git metadata or requesting broader permissions
- **AND** the host SHALL reject changes to registration, origin, branch, HEAD, MERGE_HEAD, index or files outside the allowed set before staging or continuing after a quota pause
- **AND** after a successful result for the same branch with a null PR URL, the host SHALL stage only the conflict paths, commit with provider attribution and verify the resulting tree and exactly two ordered parents (original head and pinned base)
- **AND** issue delivery, archive delivery and published PR recovery SHALL retain their resolution checks, quota budget and guarded publication rules

#### Scenario: Unsupported coder provider fails fast
- **WHEN** `coder.provider` is set to an unknown provider name
- **THEN** `SubprocessCoder.Run` returns a clear error naming the unsupported provider without spawning a broken subprocess

### Requirement: Configurable headless coder timeout
The system SHALL stop each headless coder run after `coder_timeout` minutes. Zero or omission SHALL use 30 minutes. Reviewer and ACP limits SHALL remain unchanged.

#### Scenario: Configured limit
- **WHEN** `coder_timeout` is `60`
- **THEN** implementation, review fix, conflict repair and archive runs each have a 60-minute limit

#### Scenario: Limit reached
- **WHEN** a headless coder is still running at its limit
- **THEN** the host stops the process, keeps the transcript and reports a timeout that names the limit

#### Scenario: Invalid value
- **WHEN** `coder_timeout` is negative, fractional or above 1440
- **THEN** startup and `resume` fail before dispatching work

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
