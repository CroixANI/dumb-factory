# Proposal

## Why

The statistics of the hub count only the work of factories. Maintainers also use Claude Code, Codex and Antigravity directly: to plan releases, write specifications, coordinate other agents and fix things by hand. These sessions use the same provider limits, but no figure shows them.

The harnesses already store the numbers in their local session files. Nobody has to estimate them.

An orchestrator starts the author and the reviewers of a pull request as separate threads, for example in T3 Code. Running a skill in each of them is easy to forget. The orchestrator must be able to record them too, and the maintainer wants to see what one pull request used in total.

## What Changes

- Add a skill, `record-session`. The operator runs it at the end of a session. The agent chooses a category, such as planning or coding, and runs one command of the factory binary.
- Add the command `dumb-factory session record`. It reads the stored session and stores tokens, reported cost and times by UTC day. It stores no conversation text.
- Add `--cwd <folder>` to the command. It records all root sessions of one provider that started in this folder, such as the worktree of an author or a reviewer.
- Add the optional label `--task <text>`, such as the URL of a pull request or the name of a release. The operator chooses it, and the command does not check it. An orchestrator that served several pull requests passes several labels.
- Add a section `Sessions outside factories` to the Statistics page of the hub, with totals by category, by model and by task label. Usage shared by several tasks has its own row and is not divided. The figures stay apart from the figures of factory work.
- Support Claude Code, Codex and Antigravity. Record only the session in which the operator runs the skill, and the sessions in a folder that the operator or the orchestrator names.

## Capabilities

### New Capabilities

- `session-usage`: the skill, the command, the stored records and their section on the Statistics page.

### Modified Capabilities

None. `fleet-statistics` keeps its figures and their meaning.

## Impact

A new package reads session files, including a small read-only reader for the SQLite files of Antigravity. The binary gets one command, and the user's state directory gets one small file per recorded session. With `--cwd` the command also reads the first entries of other sessions to find those of the folder. The hub reads these files and still writes nothing. Factories, scheduling, delivery and prompts stay unchanged. The command makes no network or model call.

The change builds on the existing Statistics page of [`fleet-statistics`](../../specs/fleet-statistics/spec.md). The part for Claude Code and Codex is planned for `release/0.0.13` and Antigravity for `release/0.0.14`. The design explains the [two parts](design.md#release-in-two-parts).
