# Spec Delta

## Purpose

Defines how the use of AI in sessions outside factories is recorded and shown next to factory work.

## ADDED Requirements

### Requirement: Session skill
The repository SHALL provide a skill `record-session` for Claude Code and Codex. The skill SHALL let the agent choose one category from `planning`, `orchestration`, `coding`, `review`, `operations` and `other`, use the operator's choice if there is one, and run the command. The skill SHALL NOT let the agent supply or estimate usage figures.

#### Scenario: End of a planning session
- **WHEN** the operator runs the skill in a session that prepared a release
- **THEN** the session is recorded as `planning` with the usage from its log

#### Scenario: Category from the operator
- **WHEN** the operator runs the skill and names `review`
- **THEN** the session is recorded as `review`

#### Scenario: Other sessions of the repository
- **WHEN** the skill runs without a named folder and the repository has sessions without a record
- **THEN** only the current session's root and its subagents count in one record, and unrelated sessions are neither counted nor offered

### Requirement: Skill in an orchestrating session
The skill SHALL describe how an orchestrator records itself and the sessions in the worktrees of the threads it started. It SHALL tell the agent to pass the labels of all tasks that the orchestrator served, and to name only folders made for one task.

#### Scenario: Orchestrator of one pull request
- **WHEN** the operator runs the skill in an orchestrator whose author and reviewer worked in separate worktrees
- **THEN** the orchestrator is recorded as `orchestration`, the author as `coding` and the reviewer as `review`, all with the same label

### Requirement: Record command
Without `--cwd`, `dumb-factory session record --provider <name> [--category <name>]` SHALL select the current session only through the named harness's session variable and record its root. If the variable is absent, it SHALL store nothing and explain how to run it inside a session. The command SHALL exit with code `2` for a missing or unknown provider or an unknown category. It SHALL offer no session ID flag and make no network or model call.

#### Scenario: Two sessions at the same time
- **WHEN** two sessions of one project are open and one of them runs the command
- **THEN** only the session that runs the command is recorded

#### Scenario: Harness started by another one
- **WHEN** a Claude Code session starts Codex, both variables are set, and the skill in Codex passes `codex`
- **THEN** only the Codex session is recorded

#### Scenario: Normal terminal
- **WHEN** the named provider's session variable is missing and the caller omits `--cwd`
- **THEN** it stores nothing and says that it must run inside a session

#### Scenario: Unverified session identity
- **WHEN** the ID contains path components, the log identifies a different session or the parent chain is incomplete or cyclic
- **THEN** the command fails without changing a record or guessing another session

#### Scenario: State directory is not writable
- **WHEN** a sandbox denies the write
- **THEN** the command fails and names the directory, and an earlier record stays unchanged

### Requirement: Sessions in a named folder
With `--cwd <folder>` the command SHALL record every root session of the provider whose first working folder is this folder, each in its own record with the given category. It SHALL need no session variable. Subfolders SHALL NOT match. It SHALL refuse a folder inside the runtime directory of a factory before it reads a log. Without a category it SHALL exit with code `2`. If a session cannot be recorded, it SHALL still record the others.

#### Scenario: Author with review fixes
- **WHEN** an author thread and a later fix thread of Codex worked in one worktree, and the orchestrator runs the command with `--provider codex --category coding` and this folder
- **THEN** both sessions have their own record with the category `coding`

#### Scenario: Sessions elsewhere
- **WHEN** other sessions started in a subfolder, in another folder or with another provider
- **THEN** the command does not record them

#### Scenario: Folder that no longer exists
- **WHEN** the worktree was removed and the logs of its sessions still exist
- **THEN** the command records the sessions, and a repository in an earlier record stays

#### Scenario: Folder of a factory
- **WHEN** the folder is inside the runtime directory of a factory, directly or through a link
- **THEN** the command refuses it and stores nothing

#### Scenario: Missing category for a folder
- **WHEN** a caller names a folder without a category
- **THEN** the command exits with code `2` and keeps every record unchanged

#### Scenario: One of three sessions is unreadable
- **WHEN** the folder has three sessions and one has no readable usage
- **THEN** two records are stored, and the command says that one session failed and exits with code `1`

#### Scenario: Folder without sessions
- **WHEN** no session of the provider started in the folder
- **THEN** the command stores nothing, says so and exits with code `1`

### Requirement: Task labels
The command SHALL accept an optional label `--task <text>`, which can be repeated, and SHALL store the labels as a set. It SHALL NOT check whether a label names an existing pull request or release. Labels in a new call SHALL replace the stored ones, a call without `--task` SHALL keep them, and a single empty label SHALL remove them. An empty label next to others SHALL exit with code `2`. With `--cwd` the labels SHALL apply to every recorded session.

#### Scenario: Unchecked label
- **WHEN** the operator passes `--task "release 0.0.13"`
- **THEN** the record holds this text, and the command contacts no service

#### Scenario: Orchestrator with several pull requests
- **WHEN** an orchestrator is recorded with the labels of two pull requests
- **THEN** its record holds both labels and its usage once, undivided

#### Scenario: Preserve or clear labels across a folder
- **WHEN** the operator records a folder again without `--task`
- **THEN** each root keeps its own labels even when the category changes
- **AND** a later call with a single empty label clears the labels of each recorded root

#### Scenario: Recorded again without a label
- **WHEN** a session with a label continues and is recorded again without `--task`
- **THEN** its record has the new usage and the same label

### Requirement: Usage from the session files
The command SHALL take tokens and cost only from the session files of the harness, up to the last complete total or call, and SHALL open them only for reading. It SHALL assign usage to UTC days and models. Input SHALL include cache reads and writes, and output SHALL include reasoning, each once. A cost that the harness does not report SHALL stay unknown. If the command can read no usage, it SHALL store nothing and name the harness.

#### Scenario: Session over midnight
- **WHEN** a session uses $3 up to a total before midnight UTC and $2 more up to a total after it
- **THEN** the record holds $3 for the first day and $2 for the second

#### Scenario: Two models in Codex
- **WHEN** the calls of a Codex session use 100 tokens with one model and 30 with the next
- **THEN** the record holds 100 tokens for the first model and 30 for the second, and the cost is unknown, not zero

#### Scenario: Cached input
- **WHEN** Claude Code reports 10 input, 200 cache read and 30 cache write tokens, and Codex reports 240 input tokens of which 200 are cached
- **THEN** both records hold 240 input tokens

#### Scenario: Usage after the last total
- **WHEN** a Claude Code log has messages after its last total, and the session is recorded again after the next total
- **THEN** the first record leaves these messages out, and the second one counts them once

#### Scenario: Claude Code reports an invalid model map
- **WHEN** a readable Claude Code 2.1.346 total is followed by `{"type":"cost-state","modelUsage":[]}`
- **THEN** the reader keeps the earlier usage and marks coverage partial
- **AND** if the next readable increase covers messages on two UTC days, the reader marks the days approximate

#### Scenario: Unknown format
- **WHEN** a new harness version writes files without readable usage
- **THEN** the command fails, names the harness and stores nothing

### Requirement: Incomplete usage is marked
The record SHALL be marked as partial if a total falls, if a Claude Code log has no total, if usage is left out because its values, day or origin are unclear, or if files with usage can be missing. After a fall the highest total SHALL stay. The record SHALL say `approximate days` if a part of the usage may belong to an earlier day.

#### Scenario: Total that falls
- **WHEN** the totals of a Claude Code session are 100, 80 and 110
- **THEN** the record holds 110 and is partial

#### Scenario: One total for two days
- **WHEN** a Claude Code total covers messages before and after midnight UTC
- **THEN** its usage counts on the second day and the record says `approximate days`

#### Scenario: Codex thread totals across a repeated call
- **WHEN** a Codex 0.177.3 log reports 100 tokens, repeats a 40-token response with no intermediate total and then reports 10 more tokens
- **THEN** the reader counts 150 tokens from distinct `token_usage_record.payload.response_id` values and their `usage`
- **AND** a final `payload.thread_token_usage` of 190 marks coverage partial, while 150 leaves it complete
- **AND** the reader never substitutes `turn_token_usage` or the older `token_count` for the thread total

#### Scenario: Context compaction in Codex
- **WHEN** Codex uses 20 tokens to compact the context
- **THEN** the record includes them

#### Scenario: Subagent log that cannot be read
- **WHEN** a session is recorded again after Codex compressed the log of its subagent
- **THEN** the record keeps at least the usage of the earlier one and is partial

### Requirement: One record per session
Recording a session again SHALL replace its record, but never its usage with a smaller one. Without `--cwd`, a repetition without a category SHALL keep the stored one, and a first record without a category SHALL exit with code `2`. A second command for the same session SHALL fail while the first one works.

#### Scenario: Recorded twice
- **WHEN** a session is recorded, continues and is recorded again
- **THEN** one record holds the usage of the whole session

#### Scenario: Category on a repeat
- **WHEN** a caller omits the category without naming a folder
- **THEN** an existing record keeps its category and a first recording fails with code `2`

#### Scenario: Smaller reading
- **WHEN** a session recorded with 140 tokens now reports only 100 and the operator changes the category and task labels
- **THEN** the record retains the previous usage of 140 tokens, becomes partial and receives the new category and labels
- **AND** the command warns the operator

#### Scenario: No readable usage on a repeat
- **WHEN** a repeated recording cannot read any usage
- **THEN** the command fails and the earlier record stays unchanged, including its category and labels

#### Scenario: Two commands for one session
- **WHEN** a second command for the same root starts in a subagent while the first one still reads
- **THEN** the second one fails, and the record holds the result of the first

### Requirement: No double counting
Usage of subagents SHALL count only in the session at their root. Usage inherited from another session SHALL NOT count. The command SHALL refuse a session whose working folder is inside the runtime directory of a factory.

#### Scenario: Command in a subagent
- **WHEN** the command runs in a subagent and later in its root session
- **THEN** there is one record, for the root session, and it holds the usage of both

#### Scenario: Forked session
- **WHEN** a fork inherits 500 tokens, uses 40 in its own calls, and is recorded with or without a record of the original
- **THEN** its record holds 40 tokens

#### Scenario: Subagent that repeats usage
- **WHEN** a root session uses 100 tokens, and its subagent repeats this usage and then uses 40 in its own calls
- **THEN** the record of the root session holds 140 tokens

#### Scenario: Factory agent
- **WHEN** the session belongs to a coder that a factory started
- **THEN** the command refuses it, because the factory already counts it

### Requirement: Private content stays out
A record SHALL hold only the provider, session ID, category, task labels, repository name, models, times, usage and marks for incomplete usage. Records SHALL be stored apart from the data of repositories. It SHALL NOT hold prompts, answers, titles, file names or paths from the session. Task labels SHALL come only from the caller. The command SHALL write nothing else, and its output and errors SHALL NOT quote session files.

#### Scenario: Private text in a session
- **WHEN** a session file contains a secret in a prompt, a tool result and a file name
- **THEN** neither the record nor the output contains it

#### Scenario: Owner with the name of the folder
- **WHEN** a factory works for `sessions/example` and the operator deletes all session records
- **THEN** the data of this factory stays unchanged

### Requirement: Sessions on the Statistics page
The Statistics page SHALL show `Sessions outside factories` for the selected period and repository: the number of recorded sessions, tokens and reported cost by category, by provider and model, and by task label. It SHALL appear without a listed or usable factory. These numbers SHALL NOT enter other figures, comparisons or signals. The hub SHALL only read the records.

#### Scenario: Factory work and a session on one day
- **WHEN** a factory uses $10 and a recorded session $4 on the same day
- **THEN** `All agent work` shows $10 and `Sessions outside factories` shows $4

#### Scenario: One repository
- **WHEN** the operator selects one repository
- **THEN** the section shows only sessions of this repository

#### Scenario: No usable factory
- **WHEN** sessions are recorded and no factory is listed, or all have outdated data
- **THEN** the section shows the sessions, and the repositories and their count stay as without sessions

### Requirement: Totals by task
The section SHALL add up all sessions with the same single label in one row. Sessions with several labels SHALL stand in a separate row for their set of labels, and their usage SHALL NOT be divided or added to the rows of single labels. The section SHALL say so. Sessions without a label SHALL stand in the row `No task`. Labels SHALL be shown as plain text.

#### Scenario: One pull request
- **WHEN** an orchestrator used $2, an author $5 and a reviewer $1 in the period, all with the label of one pull request
- **THEN** the row of this pull request shows three sessions and $8

#### Scenario: Orchestrator of two pull requests
- **WHEN** an orchestrator with the labels of two pull requests used $4, and their authors used $5 and $3 with one label each
- **THEN** the rows of the pull requests show $5 and $3, and a separate row with both labels shows $4

#### Scenario: Label with markup
- **WHEN** a label contains HTML
- **THEN** the page shows it as text

### Requirement: Coverage of recorded sessions
The section SHALL say that only recorded sessions count and that the turn that runs the skill can be missing. A sum with unknown costs SHALL show how many sessions it covers, and a sum with partial records SHALL read as a lower bound. A sum with `approximate days` SHALL read as approximate instead. An unreadable record SHALL be left out and counted in a note.

#### Scenario: Known and unknown cost
- **WHEN** a category has a Claude Code session with $4 and a Codex session
- **THEN** its cost reads $4, known for 1 of 2 sessions

#### Scenario: Session longer than the period
- **WHEN** a session used two models on two days and only the second day is in the period
- **THEN** it counts as one session of its category with the usage of the second day only

#### Scenario: Approximate and partial records in one row
- **WHEN** a row holds a record with `approximate days` and a partial one
- **THEN** its sum reads as approximate, not as a lower bound, and the row says that usage can be missing

#### Scenario: Nothing recorded
- **WHEN** no session is recorded in the period
- **THEN** the section says so and shows no zero cost

#### Scenario: Damaged record
- **WHEN** one of five records cannot be read
- **THEN** the section shows the other four and says that one record was left out
