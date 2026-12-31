# Design

## Context

[Session usage](../session-usage/design.md) defines the skill, the command, the record, the task labels and the page. This change adds one harness and keeps those rules.

The facts below come from public notes of two other tools ([agent-walker](https://github.com/miiiiiiich/agent-walker/blob/HEAD/docs/agy.md), [CodeBurn](https://github.com/getagentseal/codeburn/blob/main/docs/providers/antigravity.md)). We have not checked them on a real session.

| Fact | Antigravity |
| --- | --- |
| Storage | One SQLite file per conversation, with protobuf values |
| Tokens | Yes, one row per model call in `gen_metadata` |
| Reported cost | Not mentioned |
| Working folder | Yes |
| Counters | Per model call |
| Work of subagents | In separate files that name their parent |
| Session ID for a running command | Not known |

T3 Code 0.1.18 reads the databases from `~/.gemini/antigravity-cli/conversations/`, as the maintainer found on 2026-12-31. This is a hint for task 1.1, not a check of their content.

## Goals / Non-Goals

**Goals:** record Antigravity sessions with the same command, options and page as those of Claude Code and Codex. Count nothing that cannot be verified.

**Non-Goals:**

- Changes to the record, the categories, the task labels or the page.
- A general SQLite reader, or writing to SQLite files.
- An estimated price. Antigravity reports no cost, as far as we know.

## Decisions

### Same rules as the other harnesses

- **Tokens.** Input is input + cache reads + cache writes, which the files store separately. Output is the output total, which already includes thinking.
- **Model and day.** Each call names its model and usually has its own time. A session is counted by call, so it needs no total.
- **Session ID.** Without `--cwd` the command needs the variable that Antigravity sets for its commands. Task 1.1 looks for it. If there is none, stop and revise this design.
- **`--cwd`.** The working folder and the parent come from the metadata of the conversation.
- **Forks.** An Antigravity fork can hold copies of earlier calls and compaction steps, so everything up to the point of the copy is left out before anything is added. If the file does not show this point, calls that can be copies are left out and the record is partial.

### Antigravity files

The usage is in a SQLite file, and the factory may use only the Go standard library. The package therefore gets a small reader for ordinary tables of one file. It opens files for reading only, creates none next to them and takes no lock.

**One consistent state.** The session runs while the command reads, so new usage can still be in the write-ahead log, and Antigravity can move it to the main file at any moment. The reader reads the main file, the log and the header of its index twice. It uses them only if both readings are identical and the two copies of the header in the index agree. Otherwise it tries again a few times and then fails, and an earlier record stays. The index file of the log (`-shm`) says in its header which salt is current and which frame is the last committed one. From the log the reader takes exactly the frames up to this one. All must have this salt and a valid checksum, and the last one must end a commit. Later frames are ignored: they are not committed yet or remain from an earlier log.

The log alone does not show whether its end is missing. A later commit can already be in the main file while its frames in the log are damaged or gone. The earlier frames over the newer main file would then give a state that never existed. If the log does not match the index, or if it has content but no valid index, the reading is therefore invalid. This can also be a write in progress, so the reader tries again before it fails. A file with a rollback journal is refused.

**Only usage.** It reads `gen_metadata` and the column `metadata` of `steps`. The second one holds the time of a call in newer versions, and the usage of context compaction. From both it decodes only model, time, response ID and token counts, and from the metadata of the conversation the working folder and the parent. It does not read the column with prompts, answers and tool results. A response ID counts once. Failed attempts that a call repeats count, because they used tokens.

**Checked values.** The values are protobuf messages without field names. Task 1.1 fixes the list of fields and their types. A row counts only if every known field has the expected type, input and output total are both present, and the output total equals the sum of its parts. The format can omit a field that is zero, so a missing input or output total is unclear. It counts as zero only if task 1.1 finds another field in the same row that proves it. A missing cache or reasoning field is a zero, because such rows are normal. Any other row with usage is left out and makes the record partial. If no row counts, the command stores nothing.

**Calls without a time.** Such a call counts only if the nearest calls with a time before and after it are on the same UTC day. Otherwise its day is unknown. It is left out and the record is partial. This also applies to the first and the last call. If no call has a time, the command stores nothing.

The first Antigravity task checks these facts on real files, because other tools found them by reverse engineering. Agents may not have access to that folder, so the maintainer runs the check. If the files do not hold what the notes say, stop and revise this section.

Alternatives:

- **A SQLite library or the `sqlite3` program.** The first breaks the rule on dependencies, the second adds a program that hosts must install.
- **The status line of Antigravity.** Its input is documented, but it exists only in the terminal interface, not in sessions that another program starts. It also replaces a setting of the user.
- **The local server of Antigravity.** It works only while the server runs and needs a token from the arguments of its process.

## Risks / Trade-offs

- The input and cache tokens have no check value → a field that changes its meaning but not its type, or cache tokens that move to another field, would go unnoticed.
- The format changes → the reader accepts only the fields it knows and stores nothing if it finds no usage. The error names the harness, and its version if known.
- The real files differ from the notes → the maintainer checks them first, and no code is written before that.

## Migration Plan

Nothing to migrate. Existing records stay valid.
