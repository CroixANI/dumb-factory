# Spec Delta

## Purpose

Defines how the use of AI in sessions outside factories is recorded and shown next to factory work.

## ADDED Requirements

### Requirement: Session skill
The repository SHALL provide a skill `record-session` for Claude Code, Codex and Antigravity. The skill SHALL let the agent choose one category from `planning`, `orchestration`, `coding`, `review`, `operations` and `other`, use the operator's choice if there is one, and run the command. The skill SHALL NOT let the agent supply or estimate usage figures.

#### Scenario: End of a planning session
- **WHEN** the operator runs the skill in a session that prepared a release
- **THEN** the session is recorded as `planning` with the usage from its log

#### Scenario: Category from the operator
- **WHEN** the operator runs the skill and names `review`
- **THEN** the session is recorded as `review`

#### Scenario: Other sessions of the repository
- **WHEN** the skill runs and the repository has sessions without a record
- **THEN** only the current session is recorded, and the others are neither counted nor offered

### Requirement: Record command
`dumb-factory session record --category <name>` SHALL record only the session that runs it. `--provider` and `--session` SHALL select another one and SHALL be used together. If the session cannot be identified, the command SHALL store nothing and say which flags to pass. It SHALL exit with code `2` for an unknown category or provider. It SHALL make no network or model call.

#### Scenario: Two sessions at the same time
- **WHEN** two sessions of one project are open and one of them runs the command
- **THEN** only the session that runs the command is recorded

#### Scenario: No session ID
- **WHEN** the command runs in a normal terminal without `--session`
- **THEN** it stores nothing and names `--provider` and `--session`

#### Scenario: State directory is not writable
- **WHEN** a sandbox denies the write
- **THEN** the command fails and names the directory, and an earlier record stays unchanged

### Requirement: Usage from the log
The command SHALL take tokens and cost only from the session files of the harness. It SHALL assign usage to UTC days and models, count each answer once and include subagents that the files identify. A cost that the harness does not report SHALL stay unknown. A record SHALL be marked as partial if totals or single entries are missing or fail their check. If the command can read no usage, it SHALL store nothing and name the harness. It SHALL open session files only for reading.

#### Scenario: Session over midnight
- **WHEN** a session uses $3 before midnight UTC and $2 after it
- **THEN** the record holds $3 for the first day and $2 for the second

#### Scenario: Codex session
- **WHEN** a Codex session is recorded
- **THEN** its tokens are known and its cost is unknown, not zero

#### Scenario: Unknown format
- **WHEN** a new harness version writes a log without readable usage
- **THEN** the command fails, names the harness and stores nothing

#### Scenario: Running Antigravity session
- **WHEN** the operator runs the skill in an Antigravity session whose latest usage is still in the write-ahead log
- **THEN** the record includes this usage, its cost is unknown, and the files of the session stay unchanged

### Requirement: No double counting
Recording a session again SHALL replace its record. A repetition without a category SHALL keep the stored one, and a first record without a category SHALL exit with code `2`. The command SHALL refuse a session whose working folder is inside the runtime directory of a factory.

#### Scenario: Recorded twice
- **WHEN** a session is recorded, continues and is recorded again
- **THEN** one record holds the usage of the whole session

#### Scenario: Factory agent
- **WHEN** the session belongs to a coder that a factory started
- **THEN** the command refuses it, because the factory already counts it

### Requirement: Private content stays out
A record SHALL hold only the provider, session ID, category, repository name, models, times and usage. It SHALL NOT hold prompts, answers, titles, file names or paths. The command SHALL write nothing else, and its output and errors SHALL NOT quote session files.

#### Scenario: Private text in a session
- **WHEN** a session file contains a secret in a prompt, a tool result and a file name
- **THEN** neither the record nor the output contains it

### Requirement: Sessions on the Statistics page
The Statistics page SHALL show `Sessions outside factories` for the selected period and repository: the number of recorded sessions, tokens and reported cost by category and by provider and model. It SHALL say that only recorded sessions count and that the last answer of a session can be missing. These numbers SHALL NOT enter other figures, comparisons or signals. The hub SHALL only read the records. An unreadable record SHALL be left out and counted in a note.

#### Scenario: Factory work and a session on one day
- **WHEN** a factory uses $10 and a recorded session $4 on the same day
- **THEN** `All agent work` shows $10 and `Sessions outside factories` shows $4

#### Scenario: One repository
- **WHEN** the operator selects one repository
- **THEN** the section shows only sessions of this repository

#### Scenario: Nothing recorded
- **WHEN** no session is recorded in the period
- **THEN** the section says so and shows no zero cost

#### Scenario: Damaged record
- **WHEN** one of five records cannot be read
- **THEN** the section shows the other four and says that one record was left out
