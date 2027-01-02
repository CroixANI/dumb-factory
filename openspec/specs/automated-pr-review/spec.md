# automated-pr-review Specification

## Purpose

Defines multi-harness read-only headless PR code review (`claude`, `antigravity`/`agy`, `codex`), the bounded Draft PR review/fix iteration loop with per-round GitHub comments, approval promotion, human-review escalation, and the `review-pr` workflow skill.

## Design rationale

Readiness depends on complete label, review request and review lists. A partial response can hide a hold or a pending reviewer, so the factory cannot infer readiness from missing entries. Persist the round limit with the review so a later configuration change cannot rewrite the meaning of an already recorded verdict.
A verdict applies only to the reviewed SHA. Recheck the head before acting so a later push cannot inherit an earlier approval. For tool-free reviews, resolve issue references only to tracked OpenSpec documents. Issue text must never select arbitrary files on the host.

## Requirements

### Requirement: Multi-harness read-only reviewer adapters
The system SHALL execute PR code reviews via a `Reviewer` interface supporting read-only invocations (headless by default, optionally ACP for Antigravity) for `claude`, `antigravity` (`agy`), and `codex`, enforcing a structured JSON verdict schema and capturing full per-round transcript logs in `log_dir`.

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

### Requirement: Bounded Draft PR review and fix loop
When a reviewer is configured, the system SHALL open the PR as a Draft, post a structured review comment after each round, re-invoke the coder in the same worktree on `request_changes` to commit and push fixes unless the nonempty comment list contains only suggestions, and promote the PR to Ready for Review only upon `approve`.

#### Scenario: First-round approval promotes Draft PR to Ready
- **WHEN** a reviewer is configured, the host opens a Draft PR, and round `1` returns `verdict: "approve"`
- **THEN** the host posts the round `1/N` review comment on the PR, runs `gh pr ready` to mark the PR ready for review, and proceeds to `WaitForMerge`

#### Scenario: Request changes triggers coder fix in same worktree and re-review
- **WHEN** round `1` returns `verdict: "request_changes"` with an empty list or at least one non-suggestion comment, and `round < max_rounds`
- **THEN** the host posts the round `1/N` review comment, invokes the coder in the same worktree with the review comments so it fixes them, commits the verified edits on the same branch, pushes the new commit(s) to origin, and runs round `2` of review

#### Scenario: Suggestion-only change request requires a person
- **WHEN** an ordinary or resumed review has a proven `verdict: "request_changes"` with a nonempty list of only suggestion comments
- **THEN** the host leaves the PR in Draft, posts the handoff reason and applies `automation-stopped`
- **AND** the host launches no fix, sends no preserved fix for that verdict and performs no Ready transition

#### Scenario: Operational stops are independent of Change Risk
- **WHEN** a terminal fix failure or exhausted review budget stops automation
- **THEN** the host reports the operational reason, preserves manual holds and uses `automation-stopped`
- **AND** the factory never assigns `needs-human-review` without an evaluated Change Risk strictly above the configured threshold. Risk scoring is outside this change.

#### Scenario: Exhausted review rounds stop automation
- **WHEN** the final round (`round == max_rounds`) still returns `verdict: "request_changes"` (or the reviewer fails with a non-quota error, or its answer is rejected twice)
- **THEN** the host posts the final review/escalation comment, leaves the PR in Draft state, applies the `automation-stopped` label (creating it if absent, best-effort), and releases the slot without closing the PR or retrying the issue

#### Scenario: Quota reached during review or fix
- **WHEN** the reviewer or fix coder hits a quota limit in continuous mode
- **THEN** keep the Draft, preserve the current logical round and findings, and retry only the interrupted step after recovery without duplicate comments or escalation solely due to the limit
- **AND** revalidate the PR and expected published SHA before resuming, stop on closure or merge, and request human attention on an unexpected head change

### Requirement: Repository PR review skill
The repository SHALL include `.agents/skills/review-pr/SKILL.md` formatted per the Agent Skills Specification guiding the read-only reviewer to audit the diff against `AGENTS.md` and OpenSpec specifications and return structured review JSON.

#### Scenario: Review skill defines read-only rubric and JSON contract
- **WHEN** `dumb-factory` builds the review prompt from `.agents/skills/review-pr/SKILL.md`
- **THEN** the skill instructs the reviewer not to modify files, to inspect `git diff origin/main...HEAD`, `AGENTS.md`, and any referenced OpenSpec specs, to reserve `request_changes` for genuine bugs/spec violations/missing tests (approving minor nits), and to return valid `{ verdict, summary, comments }` JSON

### Requirement: Validated review decisions
The host SHALL reject error envelopes, incomplete or malformed verdicts and approvals with blocking findings across all supported output formats. Only `suggestion` and `nit`, compared without letter case and surrounding spaces, SHALL be non-blocking severities. `nit` SHALL have the meaning of `suggestion` in decisions, records and statistics. Every review prompt SHALL name the severities `critical`, `major`, `minor` and `suggestion` and state that an approval carries only `suggestion`.

#### Scenario: Approval with a nit
- **WHEN** an approval carries only comments with severity `suggestion` or `Nit`
- **THEN** the host accepts the approval

#### Scenario: Rejected answer gets one new attempt
- **WHEN** a reviewer run ends without a reported failure, but its answer is unreadable, incomplete or an approval with a critical, major, minor or unknown severity
- **THEN** the host revalidates the PR and runs the reviewer once more in the same round, also after a provider quota pause
- **AND** a shutdown that stopped scheduling prevents the new attempt and leaves the review resumable without escalation

#### Scenario: Second rejected answer
- **WHEN** the new attempt in an ordinary review also returns a rejected answer
- **THEN** the Draft stays unpromoted and the host escalates with a fixed public reason that the reviewer answer was rejected, while retaining bounded diagnostics locally
- **AND** `resume` can continue the PR as after a failed reviewer

#### Scenario: Other reviewer failure
- **WHEN** the reviewer times out, cannot start, exits with an error, returns no output or appears in an error envelope
- **THEN** the Draft stays unpromoted and the host escalates using a fixed public message without a new attempt while retaining diagnostics locally

### Requirement: Commit-specific review
The host SHALL bind each round to the clean worktree HEAD matching the verified open Draft and identify the reviewed SHA in the round comment.

#### Scenario: Change during review
- **WHEN** the worktree becomes dirty, the local branch or HEAD changes, or the remote head differs immediately before Ready
- **THEN** the host withholds promotion and escalates for manual inspection on the verified PR

#### Scenario: PR unreadable after the approval
- **WHEN** the host has tried to post the approval and the PR cannot be read from GitHub before Ready
- **THEN** the host SHALL repeat only the reads within a fixed count and time, and forced cancellation SHALL end the wait
- **AND** a repeated read SHALL permit Ready only for the reviewed head and an eligible Draft without a hold, and only if `main`, fetched again, is still the base that passed the conflict check
- **AND** if no read succeeds, the host SHALL leave the PR unchanged, keep the recorded approval and report locally that the reviewed commit was not verified, without reporting a changed head

#### Scenario: Fresh review after a fix
- **WHEN** the host pushes a correction
- **THEN** the next round requires the new published SHA to match local HEAD and only approval for that SHA permits promotion
