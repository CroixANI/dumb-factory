# automated-pr-review Specification

## Purpose

Defines multi-harness read-only headless PR code review (`claude`, `antigravity`/`agy`, `codex`), the bounded Draft PR review/fix iteration loop with per-round GitHub comments, approval promotion, human-review escalation, and the `review-pr` workflow skill.

## Requirements

### Requirement: Multi-harness read-only reviewer adapters
The system SHALL execute PR code reviews via a `Reviewer` interface supporting read-only headless invocations for `claude`, `antigravity` (`agy`), and `codex`, enforcing a structured JSON verdict schema and capturing full per-round transcript logs in `log_dir`.

#### Scenario: Antigravity (`agy`) read-only review invocation
- **WHEN** reviewer provider is `antigravity` or `agy` and the prompt fits the inline limit
- **THEN** the reviewer runs `agy -p=<prompt> --output-format json --json-schema <schema> --mode plan --sandbox` (adding `--model` and `--effort` when configured) with the entire prompt in one argument

#### Scenario: Large Antigravity review prompt
- **WHEN** a complete review prompt exceeds 120 KiB (12 KiB on Windows) and fits within the 1 MiB host budget
- **THEN** the host sends one complete user message via stream-json stdin with plan mode, sandbox, schema and configured model and effort preserved, without putting the prompt in arguments or requiring file access
- **AND** the host accepts only one successful terminal result containing a valid review and no denied actions, escalating on transport failure or incomplete output

#### Scenario: Host supplies headless Antigravity review evidence
- **WHEN** an Antigravity review round starts, including after a fix
- **THEN** the host supplies fresh local status, commits, project rules, explicitly referenced OpenSpec documents and the complete text diff against the merge base with origin/main, instructing the reviewer to use no tools
- **AND** if collection fails or the patch is empty, binary or too large to send in full, the PR remains Draft and the host escalates without submitting a partial review

#### Scenario: Codex (`codex`) read-only review invocation
- **WHEN** reviewer provider is `codex`
- **THEN** the reviewer writes the review JSON schema to a temporary file, runs `codex exec --json -s read-only --ephemeral --output-schema <schemaFile> -o <outFile> -C <workDir> -` (adding `--model` and `-c model_reasoning_effort="<level>"` independently when configured) with the review prompt on `stdin`, parses the structured JSON from `<outFile>`, and cleans up temporary files via `defer`

#### Scenario: Claude (`claude`) read-only review invocation
- **WHEN** reviewer provider is `claude`
- **THEN** the reviewer runs `claude -p --output-format json --json-schema <schema>` restricted to read-only tools (`Read,Glob,Grep,Bash(git diff *),Bash(git log *),Bash(git status *),Bash(git show *)`) (adding `--model` and `--effort` when configured) with the review prompt on `stdin`

#### Scenario: Structured review output parsing and transcript logging
- **WHEN** any reviewer harness exits
- **THEN** the system parses `{ verdict: "approve" | "request_changes", summary, comments: [{ file, line, severity, comment }] }` (supporting both CLI JSON envelopes and direct JSON) and writes the full stdout/stderr transcript to `<log_dir>/<timestamp>-review-issue-<N>-round-<R>.log`

### Requirement: Bounded Draft PR review and fix loop
When a reviewer is configured, the system SHALL open the PR as a Draft, post a structured review comment after each round, re-invoke the coder in the same worktree on `request_changes` to commit and push fixes, and promote the PR to Ready for Review only upon `approve`.

#### Scenario: First-round approval promotes Draft PR to Ready
- **WHEN** a reviewer is configured, the host opens a Draft PR, and round `1` returns `verdict: "approve"`
- **THEN** the host posts the round `1/N` review comment on the PR, runs `gh pr ready` to mark the PR ready for review, and proceeds to `WaitForMerge`

#### Scenario: Request changes triggers coder fix in same worktree and re-review
- **WHEN** round `1` returns `verdict: "request_changes"` with comments and `round < max_rounds`
- **THEN** the host posts the round `1/N` review comment, invokes the coder in the same worktree with the review comments so it fixes them and commits on the same branch, pushes the new commit(s) to origin, and runs round `2` of review

#### Scenario: Operational stops are independent of Change Risk
- **WHEN** a terminal fix failure or exhausted review budget stops automation
- **THEN** the host reports the operational reason, preserves manual holds and uses `automation-stopped`
- **AND** the factory never assigns `needs-human-review` without an evaluated Change Risk strictly above the configured threshold. Risk scoring is outside this change.

#### Scenario: Exhausted review rounds stop automation
- **WHEN** the final round (`round == max_rounds`) still returns `verdict: "request_changes"` (or the reviewer fails with a non-quota error)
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
The host SHALL reject error envelopes, incomplete or malformed verdicts and approvals with blocker findings across all supported output formats.

#### Scenario: Contradictory approval
- **WHEN** an approval lacks summary or comments, includes a blocker, or appears in an error envelope
- **THEN** the Draft stays unpromoted and the host escalates using a fixed public message while retaining diagnostics locally

### Requirement: Commit-specific review
The host SHALL bind each round to the clean worktree HEAD matching the verified open Draft and identify the reviewed SHA in the round comment.

#### Scenario: Change during review
- **WHEN** the worktree becomes dirty, the local branch or HEAD changes, or the remote head differs or cannot be verified immediately before Ready
- **THEN** the host withholds promotion and escalates for manual inspection on the verified PR

#### Scenario: Fresh review after a fix
- **WHEN** the host pushes a correction
- **THEN** the next round requires the new published SHA to match local HEAD and only approval for that SHA permits promotion
