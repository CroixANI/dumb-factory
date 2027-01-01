# Design

## Context

Each harness stores its sessions on the local machine. We checked logs of Claude Code 2.1 and Codex 0.177 on one Linux machine.

| Fact | Claude Code | Codex |
| --- | --- | --- |
| Storage | One JSONL log per session | One JSONL log per session |
| Tokens | Yes, by model | Yes |
| Reported cost | Yes, a running total in `cost-state` entries | No |
| Working folder | Yes | Yes |
| Counters | Totals for the session, usually written after a turn, without a time of their own | One `token_usage_record` per model call, with its time, model, thread ID and response ID, and a total for the thread |
| Work of subagents | Included in the root total in 2.1.346 | In separate logs with `parent_thread_id` |
| Session ID for a running command | `CLAUDE_CODE_SESSION_ID` | `CODEX_THREAD_ID` matches `session_meta.id` in the root and child logs in 0.177.3. |

No total fell in the checked logs. Of 411 Codex logs, 410 hold calls. In 409 of them the calls add up exactly to the total of the thread. The other one belongs to a subagent whose total started with inherited usage, while its calls were its own. Codex also writes an older total, `token_count`. It leaves out calls that compact the context, and it can repeat values of another session, so the command does not use it. Logs of forked Codex sessions copy the conversation but not its calls. The sum of the messages in a Claude Code log is lower than the totals in `cost-state`, because the log does not contain every model call as a message. One answer can also appear in several entries. Adding up messages is therefore only a fallback.

We found no documentation of these formats, so they can change with any version.

### Sessions started by T3 Code

An orchestrator in T3 Code starts its authors and reviewers as separate threads. The maintainer checked these facts on 2026-12-31 on one Linux machine with T3 Code 0.1.18, Claude Code 2.1.346 and codex-cli 0.177.3.

- **Claude Code.** The log of a T3 thread is in `~/.claude/projects/<folder derived from the working folder>/`, and its entries have `cwd`. 35 of the 40 latest logs have `cost-state`. It is missing while a turn runs. `CLAUDE_CODE_SESSION_ID` is set.
- **Codex.** `session_meta` has `cwd` and `originator: "T3 Code"`. In [#766](https://github.com/CroixANI/dumb-factory/issues/766) the child had a distinct ID and its own usage records. The tested forks copied context without duplicating usage records. In each `token_usage_record`, read `thread_id`, `response_id`, `model` and `usage` from the payload. Compare the increase in `payload.thread_token_usage` with the sum of distinct calls since the last total. A replay can supply a missing total but cannot add its call twice. Ignore `turn_token_usage` for this check. See the [synthetic example](../../../internal/store/testdata/codex-usage/calls.jsonl).
- **T3 Code.** It sets `T3CODE_THREAD_ID`. It has no tool that reports the usage of a thread. This design does not expect one and does not use the variable.

## Goals / Non-Goals

**Goals:** show what sessions outside factories use, by kind of work. Take every number from the harness, not from the model. Keep conversation text out of the records.

**Non-Goals:**

- Finding or offering unrecorded sessions. The command records the current session, or the sessions in a folder that the caller names.
- Other harnesses. [Antigravity](../session-usage-antigravity/proposal.md) follows as a change of its own, because it needs a SQLite reader and a check of real files.
- Estimated prices for providers that report no cost.
- Measuring how long a person or an agent worked. The harnesses record time differently.
- Checking a task label against GitHub, or finding the pull request of a session.
- Dividing the usage of one session between several tasks.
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

- **The hub reads all logs by itself.** It would miss no session, but it could not know the kind of work, and the hub would open private conversations of every project all the time. The command reads the usage of the sessions it records. In other files it reads at most the first entries, which name the working folder and a parent session.
- **Offer the other unrecorded sessions of the repository.** The operator would have to judge sessions without seeing what they were for. Running the skill in a session, or naming its folder, is the decision to count it.
- **A hook at the end of a session.** It needs a change to the user's global settings and can run without a category.

### One command

`dumb-factory session record --provider <claude|codex> [--category <name>] [--cwd <folder>] [--task <text>]...`

Require a category for a first recording and every folder call. A repeat for the current session can keep its stored category. Reject invalid arguments before changing any record.

Without `--cwd`, use only the session variable of the named provider. An agent that starts another harness can pass its own variable on. If the variable is missing, explain that the command must run inside a session and write nothing. There is no flag for the ID.

Reject IDs with path components and logs that identify a different session. Follow parent IDs to one root before choosing the record and lock. A fork alone does not establish a parent. Fail if a referenced parent is missing or the chain is cyclic.

Before enabling each harness, the maintainer verifies the session variable and the [accounting rules](#which-usage-counts) against the installed version. Record the version and findings without copying private logs. If a check contradicts these rules, revise the design and fixtures before enabling that provider. Never guess the newest session.

Check the selected session and its root against the [factory runtime directory](../../../docs/operations.md#runtime-directory-and-worktrees), including the temporary directory fallback. Refuse factory work before reading usage or writing a record. The factory already counts it.

### Sessions in a folder

With `--cwd` the command records every root session of the provider that started in this folder. An orchestrator uses it for the worktrees of the threads it started.

- **No session variable.** The folder selects the sessions, so the variable of the harness is not needed. There is still no flag for a session ID.
- **Match.** The working folder is the first `cwd` in the log. A later change of folder does not count. The path must be equal after links are resolved. Subfolders do not match. A relative path starts at the current folder. A folder that no longer exists is compared by its path, because T3 Code removes worktrees after a merge.
- **Claude Code folders.** The name of the log folder is only a hint, because two paths can give the same name. The `cwd` in the log decides.
- **Subagents.** They count in their root session, also if they worked elsewhere. A subagent in the folder with a root elsewhere is not recorded.
- **Factory folders.** A folder inside the runtime directory of the factory is refused before any log is read.
- **One category.** Apply the required category to every matched root. Apply the same [label update](#task-labels) to each record. Omitting `--task` preserves each record's own labels. Record separate author and reviewer worktrees in separate calls. Include review fixes in the author's call.
- **Several results.** Each session keeps its own record, lock and marks. If one cannot be recorded, the others are still stored. The command then says how many failed and exits with code `1`. If no session matches, it stores nothing and exits with code `1`.
- **Compressed Codex logs.** The folder of a session with only a compressed log is unknown. If such logs exist, the command says that sessions can be missing.

The call takes all sessions in the folder, whatever their age or purpose. The skill therefore uses it only for a worktree made for one task, never for the shared checkout of a project or the folder of the orchestrator. It runs the call after the threads have finished, because a running Claude Code turn has no `cost-state`. A repeated call updates the records.

Alternatives:

- **A flag for the session ID.** T3 Code gives the orchestrator thread IDs, not session IDs. A wrong ID could also select another session.
- **The originator in Codex logs.** It names T3 Code but not the task, and the other harnesses have nothing equal.

### Task labels

`--task <text>` links a session to a task, for example with the URL of a pull request or the name of a release. It is optional. The command does not check the label. It stores the text as given, and only equal texts belong together.

An orchestrator can serve several pull requests. Nobody can say which part of its usage belongs to which one, so it is not divided. The flag can be repeated, and the record holds a list of labels:

| Labels | Meaning | On the page |
| --- | --- | --- |
| None | No task named | In the row `No task` |
| One | All usage belongs to this task | In the row of the task |
| Several | The usage is shared by these tasks | In a row of its own that names all of them |

The list holds each label once, in a fixed order, so the order of the flags does not matter. Sessions with the same set of labels share a row. A new call with `--task` replaces the whole list, so a wrong label can be corrected. A call without `--task` keeps it. A single empty label, `--task ""`, removes all labels. An empty label next to others is an error.

An orchestrator that records itself again must pass the labels of all its pull requests so far. With only the latest one, its whole usage would move to that task. The skill says so.

Alternative: **a separate label for the orchestrator**, such as `release 0.0.13`. It needs no list, but the record no longer shows which pull requests the usage served. The operator can still choose such a label, because the text is free.

### One file per session

The command writes `<state directory>/dumb-factory/.sessions/<provider>-<session id>.json` and replaces it atomically. The folder stands next to the folders of repository owners. An owner name cannot start with a dot, so the two cannot collide, and the scan of the hub for factories skips it.

The command holds a lock for this session from before it reads the usage until the record is replaced. A second command for the same session fails and asks to run it again. An older reading can therefore never replace a newer one. The hub reads without a lock and sees either the old or the new record.

Repeating the command replaces the record, so the operator can run the skill at any time and again later. Without `--cwd`, a repetition without a category keeps the old one.

The record is versioned and holds:

- provider, session ID, category, the list of task labels, `owner/repo` of the working folder if its Git remote gives one, and the time of recording;
- usage by UTC day and model: tokens in the categories of the factory, and reported cost if known;
- two marks: `partial` if usage is known to be missing, and `approximate days` if a part of the usage may belong to an earlier day.

If the working folder no longer exists, the stored repository stays. A first record then has no repository. An orchestrator should therefore record before the worktree is removed.

The record holds no prompt, answer, title, file name or path from the session. A task label is text of the caller and is stored as given.

### Token categories

The record uses the categories and the meaning of `internal/runner`: input includes cache reads and cache writes, and output includes reasoning.

| Harness | Input | Output |
| --- | --- | --- |
| Claude Code | Input + cache reads + cache writes, which the harness reports separately | Output, which already includes thinking |
| Codex | Input, which already includes cached input | Output, which already includes reasoning |

### Which usage counts

- **Codex calls.** Each `token_usage_record` counts with its own usage if its thread ID is that of the log. A response ID counts once in a root session and its subagents. This leaves out everything that a log repeats from another session, also a whole sequence. The total of the thread is only a check. If it rises by more than the distinct calls since the previous total, or if the first call of a log without a parent and without an original starts above zero, calls are missing and the record is partial. A log without such entries comes from an unsupported version and gives no usage.
- **Claude Code totals.** Read cumulative counters per model from the `modelUsage` object of each `cost-state` entry. The [synthetic example](../../../internal/store/testdata/claude-totals/malformed-total.jsonl) shows the token fields and per-model `costUSD`. A malformed map does not replace the last usable totals. Count the difference between consecutive totals. Claude Code 2.1.346 includes subagent usage in the root total. Never add child messages to that total. The [verification for #762](https://github.com/CroixANI/dumb-factory/issues/762) also confirmed that `CLAUDE_CODE_SESSION_ID` selects the active log, including after a fork.
- **Claude Code forks.** An independent session starts at zero. A fork inherits the original total without a separate baseline entry. In the verified version copied messages carried the new session ID. Only new messages had a `requestRef` matching a local `api-request.id`. A missing match alone does not establish a fork. If the inherited baseline is unknown, count only provably local usage before the first total, mark coverage partial and leave unverified cost unknown. Use differences for later totals.
- **A total that falls.** The files do not say whether it is a restart or an old value. The highest total stays, lower ones add nothing, and the record is partial. The result is then a lower bound.
- **Model.** Totals of Claude Code are split by model. Codex names the model of each call.
- **Day.** Calls of Codex have their own time. A Claude Code total has no time. It gets the time of the latest entry before it that has one, because the entry directly before it often has none. If no entry before it has a time, the total is only the starting point for the next one, and the record is partial. If messages of an earlier day stand between two totals, the whole difference still goes to the later day, and the record says `approximate days`. This is rare and moves usage by one day.
- **End.** The record covers the session up to the last complete total or call. The turn that runs the skill can be missing, and the page says so. This does not make a record partial. A new recording starts from the files again, so nothing is counted twice.
- **No total.** This concerns only Claude Code, because Codex is counted by call. If a log has no `cost-state`, tokens come from its messages, each message ID once. The cost is unknown and the record is partial. The next recording uses the totals if they exist by then.
- **Subagents.** A session whose files name a parent belongs to the session at the root. The command includes these files in the root session. If it runs in a subagent, it records the root session. Subagents therefore never have a record of their own. To find them, the command reads only the first entry of other files.
- **Compressed Codex logs.** Codex can compress the log of a finished session to `.jsonl.zst`, which the standard library cannot read. If a plain copy exists, the command uses it. Otherwise a compressed log that started after the root session can belong to a subagent, and nobody can tell without reading it. The record is then partial. This can also mark a complete record, but it never hides a gap.
- **Less usage than before.** If a readable update has fewer tokens than the stored record, keep all previous usage, mark the record partial and warn the operator. Apply the requested category and label changes under the same lock. If no usage is readable or replacement fails, leave the entire previous record unchanged.
- **Forks and separate threads.** A session without a parent has its own record, also if it was forked. Its inherited usage does not count. In Codex the thread ID of a call excludes it. The command never opens the original.

### Page

The section stands after `All agent work`. It uses the selected period and repository and shows sessions, tokens and reported cost by category, by provider and model, and by task. The section says that it covers only recorded sessions.

The table by task has one row for each label, with the orchestrator, the author and the reviewers of a pull request together. Shared usage and sessions without a label have their own rows, as [Task labels](#task-labels) describes. Each session is in exactly one row, so the rows add up to the total. The section says that shared usage is not divided and not part of the rows of single tasks. A label is shown as text, not as a link, because nobody checked it.

A session counts once in each row in which it has usage in the period, and only the usage of these days is added. Rows can hold sessions with and without a cost. The sum then shows how many sessions it covers, for example `$12.40, known for 3 of 5 sessions`. If no cost is known, it reads `unknown`, never zero. A row with a partial record says that its sum is a lower bound. This does not hold if a record in the row has `approximate days`: usage from before the period can then be in the sum, so it can also be too high. Such a row reads `about`, never `at least`, and says that usage can be missing if a record is partial too.

The section does not depend on factories. It also appears if no factory is listed or none has usable data. It then adds no row to the repositories and does not change their count.

These numbers enter no other figure, comparison or signal. The observed use of weekly limits can include the same sessions, because the providers count them too, but it is a lower bound and can miss them. Records never change these points.

Sessions without a repository appear only when all repositories are selected. A repository that has sessions but no factory does not become a row of the hub.

### Installation

The binary provides the recording command. The operator invokes `.agents/skills/record-session/` from a personal session. It stays separate from the [built-in factory procedures](../../../docs/tool-setup.md#skill-resolution). The maintainer adds the local link in `.claude/skills/`. For other projects, the operator links or copies the skill into the user's skill folder for each harness.

## Risks / Trade-offs

- Operators forget the skill → the totals are too low. The section calls them `recorded sessions` and gives their number.
- An orchestrating session starts other sessions as separate threads → they count only if the orchestrator names their folders or the skill runs in them too. The skill and the page say so.
- `--cwd` names a shared checkout → old and unrelated sessions get the category and the label of this call. The skill forbids it, and the command prints the number of recorded sessions.
- Two spellings of one label → two rows. The operator records again with the right one.
- A label can hold private text, such as the URL of a private repository → it stays in the state directory and on the local page, like the repository name.
- A format changes → the reader accepts only the fields it knows and stores nothing if it finds no usage. The error names the harness, and its version if known.
- The harness runs the command in a sandbox that cannot write to the state directory, or cannot read the logs of another harness → the command fails and names the directory. The documentation gives the permission to add. The skill never asks the agent to bypass the sandbox.
- Reported cost is an estimate at API prices, also for a subscription → the page labels it as it does for factory work.
- Categories are a judgment of the model → they are a rough split, and the operator can record again with another one.

## Migration Plan

Nothing to migrate. Without records the section says that no session is recorded. Deleting the folder `.sessions` removes the data and touches no factory. A session can be recorded later as long as its log exists.
