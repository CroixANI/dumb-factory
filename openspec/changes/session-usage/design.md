# Design

## Context

Each harness stores its sessions on the local machine. We checked logs of Claude Code 2.1 and Codex 0.177 on one Linux machine. The Antigravity column comes from public notes of two other tools ([agent-walker](https://github.com/miiiiiiich/agent-walker/blob/HEAD/docs/agy.md), [CodeBurn](https://github.com/getagentseal/codeburn/blob/main/docs/providers/antigravity.md)). We have not checked it on a real session.

| Fact | Claude Code | Codex | Antigravity |
| --- | --- | --- | --- |
| Storage | One JSONL log per session | One JSONL log per session | One SQLite file per conversation, with protobuf values |
| Tokens | Yes, by model | Yes | Yes, one row per model call in `gen_metadata` |
| Reported cost | Yes, a running total in `cost-state` entries | No | Not mentioned |
| Working folder | Yes | Yes | Yes |
| Counters | Totals for the session, usually written after a turn, without a time of their own | One `token_usage_record` per model call, with its time, model, thread ID and response ID, and a total for the thread | Per model call |
| Work of subagents | Not checked | In separate logs with `parent_thread_id` | In separate files that name their parent |
| Session ID for a running command | `CLAUDE_CODE_SESSION_ID` | Probably `CODEX_THREAD_ID`, not checked | Not known |

No total fell in the checked logs. Of 411 Codex logs, 410 hold calls. In 409 of them the calls add up exactly to the total of the thread. The other one belongs to a subagent whose total started with inherited usage, while its calls were its own. Codex also writes an older total, `token_count`. It leaves out calls that compact the context, and it can repeat values of another session, so the command does not use it. Logs of forked Codex sessions copy the conversation but not its calls. The sum of the messages in a Claude Code log is lower than the totals in `cost-state`, because the log does not contain every model call as a message. One answer can also appear in several entries. Adding up messages is therefore only a fallback.

We found no documentation of these formats, so they can change with any version.

## Goals / Non-Goals

**Goals:** show what sessions outside factories use, by kind of work. Take every number from the harness, not from the model. Keep conversation text out of the records.

**Non-Goals:**

- Collecting or offering sessions in which the operator did not run the skill.
- Other harnesses.
- Estimated prices for providers that report no cost.
- Measuring how long a person or an agent worked. The harnesses record time differently.
- Linking a session to an issue, a pull request or a release.
- Publishing the records to a site.

## Decisions

### The skill chooses the category, the command counts

The skill is a short instruction. The agent picks one category from the conversation and runs the command. It reads no log and calculates nothing, because a model cannot know its own usage and can make arithmetic errors.

| Category | Meaning |
| --- | --- |
| `planning` | Releases, features, tasks and specifications |
| `orchestration` | Launching and checking other agents |
| `coding` | Changes to code or documentation made in the session |
| `review` | Review of a change |
| `operations` | Setup, builds, releases and investigation of failures |
| `other` | Everything else |

A session has one category: the kind of work that took most of it. The operator can name another one.

Alternatives:

- **The hub reads all logs by itself.** It would miss no session, but it could not know the kind of work, and the hub would open private conversations of every project all the time. The command reads the usage of one session. In other files it reads at most the entry that names a parent session.
- **Offer the other unrecorded sessions of the repository.** The operator would have to judge sessions without seeing what they were for. Running the skill in a session is the decision to count it.
- **A hook at the end of a session.** It needs a change to the user's global settings and can run without a category.

### One command

`dumb-factory session record --provider <claude|codex|antigravity> --category <name>`

The command records the session that runs it and no other. It takes the session ID only from the variable that the harness sets for its commands. There is no flag for the ID, so an old or wrong ID cannot select another session. The skill passes the provider, because an agent that starts another harness can pass its own variable on.

A harness is supported only if such a variable exists. The first task of each harness checks it. If there is none, stop and revise this design before that harness is added. The command never guesses the newest session, because several can run at the same time.

A session whose working folder is inside the runtime directory of the factory is refused. The factory already counts it.

### One file per session

The command writes `<state directory>/dumb-factory/.sessions/<provider>-<session id>.json` and replaces it atomically. The folder stands next to the folders of repository owners. An owner name cannot start with a dot, so the two cannot collide, and the scan of the hub for factories skips it.

The command holds a lock for this session from before it reads the usage until the record is replaced. A second command for the same session fails and asks to run it again. An older reading can therefore never replace a newer one. The hub reads without a lock and sees either the old or the new record.

Repeating the command replaces the record, so the operator can run the skill at any time and again later. A repetition without a category keeps the old one.

The record is versioned and holds:

- provider, session ID, category, `owner/repo` of the working folder if its Git remote gives one, and the time of recording;
- usage by UTC day and model: tokens in the categories of the factory, and reported cost if known;
- two marks: `partial` if usage is known to be missing, and `approximate days` if a part of the usage may belong to an earlier day.

It holds no prompt, answer, title, file name or path.

### Token categories

The record uses the categories and the meaning of `internal/runner`: input includes cache reads and cache writes, and output includes reasoning.

| Harness | Input | Output |
| --- | --- | --- |
| Claude Code | Input + cache reads + cache writes, which the harness reports separately | Output, which already includes thinking |
| Codex | Input, which already includes cached input | Output, which already includes reasoning |
| Antigravity | Input + cache reads + cache writes, which the files store separately | Output total, which already includes thinking |

### Which usage counts

- **Codex calls.** Each `token_usage_record` counts with its own usage if its thread ID is that of the log. A response ID counts once in a root session and its subagents. This leaves out everything that a log repeats from another session, also a whole sequence. The total of the thread is only a check. If it rises by more than the next call, or if the first call of a log without a parent and without an original starts above zero, calls are missing and the record is partial. A log without such entries comes from an unsupported version and gives no usage.
- **Claude Code totals.** The usage between two totals is their difference. A session starts at zero.
- **A total that falls.** The files do not say whether it is a restart or an old value. The highest total stays, lower ones add nothing, and the record is partial. The result is then a lower bound.
- **Model.** Totals of Claude Code are split by model. Codex and Antigravity name the model of each call.
- **Day.** Calls of Codex and Antigravity have their own time. A Claude Code total has no time. It gets the time of the latest entry before it that has one, because the entry directly before it often has none. If no entry before it has a time, the total is only the starting point for the next one, and the record is partial. If messages of an earlier day stand between two totals, the whole difference still goes to the later day, and the record says `approximate days`. This is rare and moves usage by one day.
- **End.** The record covers the session up to the last complete total or call. The turn that runs the skill can be missing, and the page says so. This does not make a record partial. A new recording starts from the files again, so nothing is counted twice.
- **No total.** This concerns only Claude Code, because the other two are counted by call. If a log has no `cost-state`, tokens come from its messages, each message ID once. The cost is unknown and the record is partial. The next recording uses the totals if they exist by then.
- **Subagents.** A session whose files name a parent belongs to the session at the root. The command includes these files in the root session. If it runs in a subagent, it records the root session. Subagents therefore never have a record of their own. To find them, the command reads only the first entry of other files.
- **Compressed Codex logs.** Codex can compress the log of a finished session to `.jsonl.zst`, which the standard library cannot read. If a plain copy exists, the command uses it. Otherwise a compressed log that started after the root session can belong to a subagent, and nobody can tell without reading it. The record is then partial. This can also mark a complete record, but it never hides a gap.
- **Less usage than before.** If a new reading holds fewer tokens than the stored record, files are missing. The stored usage stays, the record becomes partial, and the command says so. A new category still applies.
- **Forks and separate threads.** A session without a parent has its own record, also if it was forked. Its inherited usage does not count. In Codex the thread ID of a call excludes it. An Antigravity fork can hold copies of earlier calls and compaction steps, so everything up to the point of the copy is left out before anything is added. If the file does not show this point, calls that can be copies are left out and the record is partial. The command never opens the original.

### Antigravity files

The usage is in a SQLite file, and the factory may use only the Go standard library. The package therefore gets a small reader for ordinary tables of one file. It opens files for reading only, creates none next to them and takes no lock.

**One consistent state.** The session runs while the command reads, so new usage can still be in the write-ahead log, and Antigravity can move it to the main file at any moment. The reader reads the main file, the log and the header of its index twice. It uses them only if both readings are identical and the two copies of the header in the index agree. Otherwise it tries again a few times and then fails, and an earlier record stays. The index file of the log (`-shm`) says in its header which salt is current and which frame is the last committed one. From the log the reader takes exactly the frames up to this one. All must have this salt and a valid checksum, and the last one must end a commit. Later frames are ignored: they are not committed yet or remain from an earlier log.

The log alone does not show whether its end is missing. A later commit can already be in the main file while its frames in the log are damaged or gone. The earlier frames over the newer main file would then give a state that never existed. If the log does not match the index, or if it has content but no valid index, the reading is therefore invalid. This can also be a write in progress, so the reader tries again before it fails. A file with a rollback journal is refused.

**Only usage.** It reads `gen_metadata` and the column `metadata` of `steps`. The second one holds the time of a call in newer versions, and the usage of context compaction. From both it decodes only model, time, response ID and token counts, and from the metadata of the conversation the working folder and the parent. It does not read the column with prompts, answers and tool results. A response ID counts once. Failed attempts that a call repeats count, because they used tokens.

**Checked values.** The values are protobuf messages without field names. Task 1.4 fixes the list of fields and their types. A row counts only if every known field has the expected type, input and output total are both present, and the output total equals the sum of its parts. The format can omit a field that is zero, so a missing input or output total is unclear. It counts as zero only if task 1.4 finds another field in the same row that proves it. A missing cache or reasoning field is a zero, because such rows are normal. Any other row with usage is left out and makes the record partial. If no row counts, the command stores nothing.

**Calls without a time.** Such a call counts only if the nearest calls with a time before and after it are on the same UTC day. Otherwise its day is unknown. It is left out and the record is partial. This also applies to the first and the last call. If no call has a time, the command stores nothing.

The first Antigravity task checks these facts on real files, because other tools found them by reverse engineering. Agents may not have access to that folder, so the maintainer runs the check. If the files do not hold what the notes say, stop and revise this section. Claude Code and Codex do not depend on it and can ship first.

Alternatives:

- **A SQLite library or the `sqlite3` program.** The first breaks the rule on dependencies, the second adds a program that hosts must install.
- **The status line of Antigravity.** Its input is documented, but it exists only in the terminal interface, not in sessions that another program starts. It also replaces a setting of the user.
- **The local server of Antigravity.** It works only while the server runs and needs a token from the arguments of its process.

### Page

The section stands after `All agent work`. It uses the selected period and repository and shows sessions, tokens and reported cost by category and by provider and model. The section says that it covers only recorded sessions.

A session counts once in each row in which it has usage in the period, and only the usage of these days is added. Rows can hold sessions with and without a cost. The sum then shows how many sessions it covers, for example `$12.40, known for 3 of 5 sessions`. If no cost is known, it reads `unknown`, never zero. A row with a partial record says that its sum is a lower bound. This does not hold if a record in the row has `approximate days`: usage from before the period can then be in the sum, so it can also be too high. Such a row reads `about`, never `at least`, and says that usage can be missing if a record is partial too.

The section does not depend on factories. It also appears if no factory is listed or none has usable data. It then adds no row to the repositories and does not change their count.

These numbers enter no other figure, comparison or signal. The observed use of weekly limits can include the same sessions, because the providers count them too, but it is a lower bound and can miss them. Records never change these points.

Sessions without a repository appear only when all repositories are selected. A repository that has sessions but no factory does not become a row of the hub.

### Installation

The skill lives in `.agents/skills/record-session/`. The maintainer adds the link in `.claude/skills/`, because the factory does not commit symbolic links. To use it in other projects, the operator links or copies it into the user's skill folder. The documentation shows how for each harness. When [embedded skills](../repo-init-and-embedded-skills/proposal.md) ship, that change decides whether the binary contains this skill.

## Risks / Trade-offs

- Operators forget the skill → the totals are too low. The section calls them `recorded sessions` and gives their number.
- An orchestrating session starts other sessions as separate threads → they count only if the skill runs in them too. The skill and the page say so.
- A format changes → the reader accepts only the fields it knows and stores nothing if it finds no usage. The error names the harness, and its version if known. Antigravity carries the highest risk: its input and cache tokens have no check value. A field that changes its meaning but not its type, or cache tokens that move to another field, would go unnoticed.
- The harness runs the command in a sandbox that cannot write to the state directory → the command fails and names the directory. The documentation gives the permission to add. The skill never asks the agent to bypass the sandbox.
- Reported cost is an estimate at API prices, also for a subscription → the page labels it as it does for factory work.
- Categories are a judgment of the model → they are a rough split, and the operator can record again with another one.

## Migration Plan

Nothing to migrate. Without records the section says that no session is recorded. Deleting the folder `.sessions` removes the data and touches no factory. A session can be recorded later as long as its log exists.
