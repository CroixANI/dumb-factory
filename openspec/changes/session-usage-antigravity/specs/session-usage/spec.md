# Spec Delta

## ADDED Requirements

### Requirement: Antigravity sessions
The command SHALL also accept the provider `antigravity`, with and without `--cwd`, and the skill SHALL support it. The rules for records, categories, task labels, subagents, forks and private content SHALL apply as for the other harnesses. A cost that Antigravity does not report SHALL stay unknown.

#### Scenario: Current session
- **WHEN** the operator runs the skill in an Antigravity session
- **THEN** only this session is recorded, with its tokens by day and model and an unknown cost

#### Scenario: Reviewer in a worktree
- **WHEN** an orchestrator names the worktree of an Antigravity reviewer with `--cwd` and the label of a pull request
- **THEN** the session is recorded, and the page adds it to the row of this pull request

#### Scenario: Fork with copied calls
- **WHEN** a fork holds copies of the calls of its original and then uses 40 tokens
- **THEN** its record holds 40 tokens

### Requirement: Incomplete Antigravity usage
Usage whose values, day or origin are unclear SHALL be left out, and the record SHALL then be partial.

#### Scenario: Call without a time
- **WHEN** an Antigravity call has no time and the calls before and after it are on two days
- **THEN** the record leaves it out and is partial

#### Scenario: Harness without totals
- **WHEN** all calls of an Antigravity session have verified values and times
- **THEN** the record is not partial

### Requirement: Consistent reading of a running Antigravity session
The command SHALL use one committed state of the conversation file and its write-ahead log. If the files keep changing or the log is damaged, it SHALL fail after a few attempts and keep an earlier record. It SHALL NOT read columns with prompts, answers or tool results. An entry whose token counts cannot be verified SHALL NOT count as zero.

#### Scenario: Usage in the write-ahead log
- **WHEN** the latest usage is still in the write-ahead log
- **THEN** the record includes it, its cost is unknown, and the files of the session stay unchanged

#### Scenario: Log reused during reading
- **WHEN** Antigravity moves the log into the main file and writes new frames of the same size while the command reads
- **THEN** the command does not mix the two states: it reads again or fails

#### Scenario: Damaged log
- **WHEN** a commit is already in the main file and its frames in the log are damaged or missing
- **THEN** the command fails and does not combine earlier frames with the newer file

#### Scenario: Missing token fields
- **WHEN** a new version stores the input or the output tokens of all calls in other fields
- **THEN** the command fails and stores nothing, instead of recording zero tokens
