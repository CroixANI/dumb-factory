# Design

## Context

Each harness stores its sessions on the local machine. We checked logs of Claude Code 2.1 and Codex 0.177 on one Linux machine. The Antigravity column comes from public notes of two other tools ([agent-walker](https://github.com/miiiiiiich/agent-walker/blob/HEAD/docs/agy.md), [CodeBurn](https://github.com/getagentseal/codeburn/blob/main/docs/providers/antigravity.md)). We have not checked it on a real session.

| Fact | Claude Code | Codex | Antigravity |
| --- | --- | --- | --- |
| Storage | One JSONL log per session | One JSONL log per session | One SQLite file per conversation, with protobuf values |
| Tokens | Yes, by model | Yes | Yes, one row per model call in `gen_metadata` |
| Reported cost | Yes, a running total in `cost-state` entries | No | Not mentioned |
| Working folder | Yes | Yes | Yes |
| Counters | Cumulative, never fell in the checked logs | Cumulative, never fell in the checked logs | Per model call |
| Work of subagents | Not checked | In separate logs | In separate files that name their parent |
| Session ID for a running command | `CLAUDE_CODE_SESSION_ID` | Probably `CODEX_THREAD_ID`, not checked | Not known |

The sum of the messages in a Claude Code log is lower than the totals in `cost-state`, because the log does not contain every model call as a message. One answer can also appear in several entries. Adding up messages is therefore only a fallback.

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

`dumb-factory session record --category <name> [--provider <claude|codex|antigravity> --session <id>]`

Without `--provider` and `--session` the command records the session that runs it. If the harness gives no ID to its commands, the skill passes both flags. The command never guesses the newest log, because several sessions can run at the same time.

A session whose working folder is inside the runtime directory of the factory is refused. The factory already counts it.

### One file per session

The command writes `<state directory>/sessions/<provider>-<session id>.json` and replaces it atomically. Each file has one writer, so recorded sessions need no lock and do not affect the single telemetry writer of a factory. Repeating the command replaces the record, so the operator can run the skill at any time and again later. A repetition without a category keeps the old one.

The record is versioned and holds:

- provider, session ID, category, `owner/repo` of the working folder if its Git remote gives one, and the time of recording;
- usage by UTC day and model: tokens in the categories of the factory, and reported cost if known.

It holds no prompt, answer, title, file name or path.

### Usage by day

Sessions can last for days, and the Statistics page works with UTC days. The reader takes the increase between two cumulative counters and assigns it to the day of the later one. An entry without its own time uses the last time seen before it. A counter that falls starts a new sum, so its new value counts in full.

If a Claude Code log has no `cost-state`, tokens come from its messages, each message ID once. The cost is then unknown and the record is marked as partial. The rows of Antigravity already belong to single model calls and count on their own day. A session of Codex or Antigravity includes its subagents if their files name the parent. Usage copied from a parent into the log of a fork counts once.

The skill runs before the last answer of the session, so that answer is missing. The page says so.

### Antigravity files

The usage is in a SQLite file, and the factory may use only the Go standard library. The package therefore gets a small reader for what it needs: ordinary tables of one file, including changes that are still in its write-ahead log, because the session runs while the command reads. It opens files for reading only, creates none next to them and takes no lock. It reads the usage table and the fields that hold model, time, working folder and parent. It does not read the tables with the conversation.

The values are protobuf messages without field names. The reader checks each row: the output total must equal the sum of its parts. A row that fails is left out and the record is marked as partial. If no row passes, the command stores nothing.

The first Antigravity task checks these facts on real files, because other tools found them by reverse engineering. Agents may not have access to that folder, so the maintainer runs the check. If the files do not hold what the notes say, stop and revise this section.

Alternatives:

- **A SQLite library or the `sqlite3` program.** The first breaks the rule on dependencies, the second adds a program that hosts must install.
- **The status line of Antigravity.** Its input is documented, but it exists only in the terminal interface, not in sessions that another program starts. It also replaces a setting of the user.
- **The local server of Antigravity.** It works only while the server runs and needs a token from the arguments of its process.

### Page

The section stands after `All agent work`. It uses the selected period and repository and shows sessions, tokens and reported cost by category and by provider and model. An unknown cost stays unknown. The section says that it covers only recorded sessions.

These numbers enter no other figure, comparison or signal. The observed use of weekly limits already includes them, because the providers count both.

Sessions without a repository appear only when all repositories are selected. A repository that has sessions but no factory does not become a row of the hub.

### Installation

The skill lives in `.agents/skills/record-session/` and is linked in `.claude/skills/`, like the other skills. To use it in other projects, the operator links or copies it into the user's skill folder. The documentation shows how for each harness. When [embedded skills](../repo-init-and-embedded-skills/proposal.md) ship, that change decides whether the binary contains this skill.

## Risks / Trade-offs

- Operators forget the skill → the totals are too low. The section calls them `recorded sessions` and gives their number.
- An orchestrating session starts other sessions as separate threads → they count only if the skill runs in them too. The skill and the page say so.
- A format changes → the reader accepts only the fields it knows and stores nothing if it finds no usage. The error names the harness, and its version if known. Antigravity carries the highest risk, because its input tokens have no check value. A wrong reading of them would go unnoticed.
- The harness runs the command in a sandbox that cannot write to the state directory → the command fails and names the directory. The documentation gives the permission to add. The skill never asks the agent to bypass the sandbox.
- Reported cost is an estimate at API prices, also for a subscription → the page labels it as it does for factory work.
- Categories are a judgment of the model → they are a rough split, and the operator can record again with another one.

## Migration Plan

Nothing to migrate. Without records the section says that no session is recorded. Deleting the `sessions` folder removes the data. A session can be recorded later as long as its log exists.
