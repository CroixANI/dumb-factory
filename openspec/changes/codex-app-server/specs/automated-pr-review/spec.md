# Spec Delta

## MODIFIED Requirements

### Requirement: Multi-harness read-only reviewer adapters
The system SHALL support read-only review through the reviewer interface for Claude, Antigravity and Codex. Headless review remains the default and saves the full transcript in `log_dir`. Optional Antigravity ACP and Codex App Server sessions SHALL keep private diagnostics and enforce the same structured verdict schema.

#### Scenario: Antigravity (`agy`) read-only review invocation
- **WHEN** headless reviewer provider is `antigravity` or `agy` and the complete prompt is at most 120 KiB (12 KiB on Windows)
- **THEN** the reviewer runs `agy --output-format stream-json --json-schema <schema> --mode plan --sandbox -p=<prompt>` (adding `--model` and `--effort` when configured) with the entire prompt in one argument

#### Scenario: Large Antigravity review prompt
- **WHEN** a headless Antigravity review prompt exceeds 120 KiB (12 KiB on Windows) and fits within the 1 MiB host budget
- **THEN** the reviewer uses `--input-format stream-json -p=` in place of `-p=<prompt>` and the host sends one newline-terminated JSON user event (`{"event":"user","message":{"content":"<complete prompt>"}}`) on stdin
- **AND** the invocation retains stream-json output, plan mode, sandbox, schema and configured model and effort

#### Scenario: Host supplies headless Antigravity review evidence
- **WHEN** a headless Antigravity review round starts, including after a fix
- **THEN** the host supplies fresh local status, commits, `AGENTS.md` and `openspec/config.yaml` when the reviewed commit tracks them, OpenSpec documents explicitly referenced by path in the issue body, and the complete text diff against the merge base with `origin/main`, instructing the reviewer to use no tools
- **AND** a repository without `AGENTS.md` or `openspec/config.yaml` is reviewed without that file
- **AND** a missing referenced OpenSpec document, another collection failure, an empty or binary patch, invalid text, or a complete prompt over 1 MiB stops the review before invoking the harness. In the ordinary review loop this triggers Draft escalation

#### Scenario: Codex (`codex`) read-only review invocation
- **WHEN** headless reviewer provider is `codex`
- **THEN** the reviewer writes the review JSON schema to a temporary file, runs `codex exec --json -s read-only --ephemeral --output-schema <schemaFile> -o <outFile> -C <workDir> -` (adding `--model` and `-c model_reasoning_effort="<level>"` independently when configured) with the review prompt on `stdin`, parses the structured JSON from `<outFile>`, and cleans up temporary files via `defer`
- **AND** stdout JSONL provides progress and input/output token usage from `turn.completed`. A `turn.failed` event or a missing, empty, oversized or invalid final output file fails the review

#### Scenario: Claude (`claude`) read-only review invocation
- **WHEN** headless reviewer provider is `claude`
- **THEN** the reviewer runs `claude -p --output-format stream-json --verbose --json-schema <schema> --allowedTools "Read,Glob,Grep,Bash(git diff *),Bash(git log *),Bash(git status *),Bash(git show *)" --max-turns 50 --settings '{"crossSessionInbound":"refuse"}'` (adding `--model` and `--effort` when configured) with the review prompt on stdin. The review instructions require read-only inspection

#### Scenario: Claude and Antigravity streamed verdicts
- **WHEN** the headless reviewer emits stream events
- **THEN** Claude supplies its last `type=result` envelope and Antigravity supplies one terminal `event=result` with a successful nested `result` and no denied actions. Intermediate events provide progress
- **AND** missing or invalid results, and repeated results other than Claude follow-up turns, fail the review. The host reads token usage, turn count and cost from these results when reported and leaves missing metrics unknown
- **AND** a legacy single JSON payload without stream events may be parsed for Claude or for an inline Antigravity invocation

#### Scenario: Claude verdicts disagree across follow-up turns
- **WHEN** Claude returns a verdict and a follow-up turn of the same session returns a different one
- **THEN** the last verdict decides the round in either direction, after the same validation as a single verdict
- **AND** an error in any turn, an unfinished turn or a missing or invalid verdict in the follow-up fails the review even if another verdict was valid

#### Scenario: Structured review output parsing and transcript logging
- **WHEN** a headless reviewer harness exits
- **THEN** the system validates `{ verdict: "approve" | "request_changes", summary, comments: [{ file, line, severity, comment }] }` from the selected output (supporting CLI JSON envelopes and direct JSON) and captures the full stdout/stderr transcript in `<log_dir>/<timestamp>-<random>-review-issue-<N>-round-<R>.log` for the ordinary issue review

#### Scenario: Explicit ACP review
- **WHEN** an Antigravity reviewer with `transport: "acp"` runs during a new review, fix verification or resume
- **THEN** it runs the configured executable directly with `acp --sandbox` for one bounded session per attempt with plan-mode inspection and a typed MCP verdict for the verified revision, preserving the existing read-only review schema and private transcript policy
- **AND** unsupported role or provider combinations with ACP fail before dispatch

#### Scenario: Explicit Codex App Server review
- **WHEN** a Codex reviewer selects `transport: "app-server"` for initial review, verification of a fix or authorized resume
- **THEN** the host supplies the pinned assignment in an independent read-only thread with only the `submit_review` MCP tool
- **AND** only a validated verdict from a successful attempt can enter the existing round and Ready checks

#### Scenario: Incomplete path list in an App Server assignment
- **WHEN** the changed paths exceed the assignment limit
- **THEN** the host identifies the list as incomplete and supplies the pinned command for the full listing
- **AND** the reviewer must inspect the full pinned diff and requirements before approval

#### Scenario: Changed evidence during App Server review
- **WHEN** the checkout becomes dirty, the assigned branch changes or the host cannot confirm the same open Draft PR, base and head after review
- **THEN** the host discards the verdict without posting it, starting a fix or marking the PR Ready
