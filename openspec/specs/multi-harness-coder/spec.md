# multi-harness-coder Specification

## Purpose

Defines symmetric multi-harness execution for the coding role so `dumb-factory` can run `claude`, `antigravity` (`agy`), or `codex` interchangeably as the headless coder alongside any supported reviewer.

## Requirements

### Requirement: Multi-harness headless coder adapters
The system SHALL support `claude`, `antigravity` (`agy`), and `codex` as headless coder providers in `SubprocessCoder`, enforcing the structured coder JSON schema and saving full stdout/stderr transcripts to `log_dir`.

#### Scenario: Claude coder invocation
- **WHEN** `coder.provider` resolves to `claude` (including legacy string `"coder": "claude"`)
- **THEN** `SubprocessCoder` invokes `claude -p --output-format stream-json --verbose --json-schema <coderSchema> --permission-mode acceptEdits --allowedTools <tools> --max-turns 200` (plus `--model` and `--effort` when configured) with the prompt on stdin
- **AND** for host-managed edits the tools permit file editing, Git inspection and the program of each check declared in the factory configuration, with any arguments. No build tool is allowed by default. The host excludes direct Git staging, committing, branch switching, merging and pushing from Claude's tools. Conflict repair uses the same edit-only permissions.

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
- **AND** the coder SHALL resolve those files and run required checks without writing Git metadata or requesting broader permissions
- **AND** the coder MAY edit the contents of existing regular files that differ between the original head and pinned base when the combined result needs it
- **AND** the host SHALL reject changes to registration, origin, branch, HEAD, MERGE_HEAD, index or files outside this set before staging or continuing after a quota pause
- **AND** after a successful result for the same branch with a null PR URL, the host SHALL stage only the conflict paths and accepted content edits, commit with provider attribution and verify the resulting tree and exactly two ordered parents (original head and pinned base)
- **AND** issue delivery, archive delivery and published PR recovery SHALL retain their resolution checks, quota budget and guarded publication rules

#### Scenario: Clean automatic merge breaks the build
- **WHEN** a conflict merge also contains a cleanly merged file that breaks the build or tests, and the coder fixes it within the accepted set
- **THEN** the host SHALL commit the fix in the same merge and list the files adjusted outside the conflict in the commit message and the log

#### Scenario: Declared check fails after a conflict merge
- **WHEN** a check declared in the factory configuration fails on the unpushed commit of a conflict merge
- **THEN** the host SHALL replace that commit instead of adding one on top. It SHALL start the same merge again from the same original head and pinned base and restore the contents of the rejected resolution for the coder
- **AND** the accepted set, the refusals and the two ordered parents SHALL apply to the replacement, and the host SHALL repeat the resolution verification
- **AND** the host SHALL push only the SHA on which the resolution verification and every declared check passed
- **AND** the replaced commit SHALL NOT count as unpublished work when the host releases the worktree

#### Scenario: Edit outside the accepted set
- **WHEN** the coder changes a file that is identical on both sides, or adds, deletes, changes the mode of or edits a protected path outside the conflict paths
- **THEN** the host SHALL refuse to commit or push and SHALL retain the worktree

#### Scenario: Cleanly merged file restored to an earlier version
- **WHEN** the coder leaves an accepted file outside the conflict paths identical to its version at the original head, the pinned base or any merge base
- **THEN** the host SHALL refuse to commit or push and SHALL retain the worktree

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
- **THEN** it requires a `type=result` envelope from Claude or one terminal `event=result` with a successful nested `result` and no denied actions from Antigravity
- **AND** missing or invalid results, and repeated results other than Claude follow-up turns, fail the run. The host reads token usage, turn count and cost from these results when reported and leaves missing metrics unknown

#### Scenario: Claude follow-up turns
- **WHEN** a Claude stream for any role contains several `type=result` records because background work started further turns
- **THEN** the host SHALL act only on the last result, and an earlier valid result SHALL NOT replace a last result that lacks a valid structured output
- **AND** the host SHALL fail the run when Claude starts another main turn after the last result without returning a new one
- **AND** the host SHALL log how many results there were and whether the last one was accepted, without their content

#### Scenario: One of several Claude results failed
- **WHEN** any result in the stream is an error, even if a later result is successful
- **THEN** the host SHALL fail the run with the latest failed result
- **AND** the only exception is a quota failure, which SHALL pause the provider and retry the step as for a single result

#### Scenario: Origin of further Claude results
- **WHEN** a stream contains a further result
- **THEN** the host SHALL accept its origin only if it is `task-notification` without a `subkind`, `auto-continuation`, or `peer` with a `senderTaskId` and neither `fromSession` nor `verifiedPeerPid`, which identifies a subagent of the same session
- **AND** any other, unknown, unreadable or missing origin SHALL make the stream contradictory
- **AND** the first result SHALL have no origin or the origin `human`

#### Scenario: Identity and order of Claude results
- **WHEN** a further result lacks a `session_id` or differs from the first one, or a present `result_index` does not equal the position of its result counted from zero
- **THEN** the host SHALL reject the stream as contradictory even if a valid follow-up result comes later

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

### Requirement: Claude sessions refuse outside messages
The host SHALL start every headless Claude role with `--settings '{"crossSessionInbound":"refuse"}'`, so that other sessions cannot add instructions to a running turn.

#### Scenario: Another session sends a message
- **WHEN** another Claude session on the machine messages a running coder or reviewer
- **THEN** Claude Code drops the message before the model sees it
- **AND** if a managed setting overrides this value, the host still rejects results of turns started by that message
