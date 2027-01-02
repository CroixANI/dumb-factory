---
name: record-session
description: Record the token usage and reported cost of this Claude Code or Codex session, and of the worktree threads that an orchestrator started, with `dumb-factory session record`. Use when the operator asks to record or count a session outside a factory.
---

# Record a session

Use this skill when the operator asks to record the current session. `dumb-factory session record` reads the usage from the logs of the harness and stores one record per root session. The hub shows the records in its statistics. The [operations guide](https://github.com/CroixANI/dumb-factory/blob/main/docs/operations.md#record-a-session-outside-factories) describes the command.

## Rules

- Take every number from the command. Never read the logs, estimate, add up or convert usage yourself. Report the output of the command as it is.
- Run the command as an ordinary shell command of this session. Never bypass the sandbox, and never request elevated permissions for it. If it cannot write the state directory or read the logs, show the error to the operator and point to [Sandbox permissions](https://github.com/CroixANI/dumb-factory/blob/main/docs/tool-setup.md#sandbox-permissions).
- Record after the work is finished, as the last step. The turn that runs the command can be missing from the record. A later run updates the record.
- Exit code `1` means that nothing was stored for the failed sessions. Exit code `2` means invalid arguments. Report the error and do not retry with other sessions or folders.

## Provider

Pass the provider of the harness whose sessions you record.

| Provider | Harness |
| --- | --- |
| `claude` | Claude Code |
| `codex` | Codex |

Without `--cwd`, the command reads only the session variable of the named provider, so it records only the session that runs it.

## Category

Use the category that the operator names. Otherwise choose the kind of work that took most of the session.

| Category | Work |
| --- | --- |
| `planning` | Releases, features, tasks and specifications |
| `orchestration` | Launching and checking other agents |
| `coding` | Changes to code or documentation made in the session |
| `review` | Review of a change |
| `operations` | Setup, builds, releases and investigation of failures |
| `other` | Everything else |

## Task labels

- `--task <label>` links the session to a task, such as the URL of a pull request or the name of a release. It is optional. Use exactly the same text for every session of one task.
- Repeat `--task` when the session served several tasks. The usage is not divided between them.
- A call with `--task` replaces all stored labels. A call without it keeps them. A single `--task ""` removes them.

## Record the current session

```sh
dumb-factory session record --provider <provider> --category <category>
dumb-factory session record --provider <provider> --category <category> --task <pull-request-url>
```

The output names the root session, its category and its labels, and says if the usage is incomplete.

## Record an orchestrator and its threads

An orchestrator, for example in T3 Code, starts its authors and reviewers as separate threads. Each thread is a session of its own. It counts only if the orchestrator records its folder or the skill runs inside the thread.

1. Start each thread in its own worktree made for one task. Keep the author and each reviewer in separate worktrees. A review fix thread can reuse the author's worktree, even with another provider.
2. Wait until every thread that worked in the worktree has finished. A Claude Code turn that still runs has no total yet.
3. Record each worktree before it is removed, so that the record keeps the repository. Pass the provider of the thread, which can differ from yours. A call reads the sessions of one provider only. Make one call for each provider that ran a thread in the worktree, with the same category and labels. When the author and the review fixes used the same provider, one call covers both.

   ```sh
   dumb-factory session record --provider <author-provider> --category coding --cwd <author-worktree> --task <pull-request-url>
   dumb-factory session record --provider <fix-provider> --category coding --cwd <author-worktree> --task <pull-request-url>
   dumb-factory session record --provider <reviewer-provider> --category review --cwd <reviewer-worktree> --task <pull-request-url>
   ```

4. Record yourself last as `orchestration`. Pass the labels of all tasks that you served so far, not only the latest. With one label, all of your usage moves to that task.

   ```sh
   dumb-factory session record --provider <provider> --category orchestration --task <first-pull-request-url> --task <second-pull-request-url>
   ```

5. For each call, compare `recorded <n> of <total>` with the number of threads of that provider that you started in the worktree. Tell the operator about any difference.

Never pass `--cwd` for the shared checkout of a project, the main checkout or your own folder. The call records every session that ever started in the folder, whatever its age or purpose, with the category and the labels of this call. If a thread worked in such a folder, ask the operator to run this skill inside that thread instead.
