# Design

## Context

The host already reads Markdown into prompts and supplies an output schema to the harness. Ship instructions in the binary so each repository can start without installing agent-discovery files.

## Goals / Non-Goals

Provide generic skills and reusable worker bindings, retain explicit paths and leave the checkout unchanged during setup. Existing Git, GitHub CLI, harness and user configuration prerequisites still apply. No automatic provisioning, interactive skill registration, workflow graph execution or OpenSpec CLI installation.

## Decisions

### Skills

Embed plain Markdown using `go:embed`. A skill describes the procedure. The host supplies task context, permissions and the expected response contract independently. The host supplies the project checks from [repository commands](#repository-commands). Keep OpenSpec conventions confined to workflows that use them.

Resolve a logical skill from the trusted repository root in order:

1. An explicit path from configuration (a future selected stage may provide its own explicit path).
2. `.dumb-factory/skills/<name>.md`.
3. Existing `.agents/skills/<name>/SKILL.md`.
4. The bundled instruction.

Keep omitted paths distinct from defaults during setup. Only absent implicit candidates allow fallback. Reject unreadable or empty overrides and paths escaping the root. Log the selected source without dumping prompt contents. Read from the trusted checkout before execution so a proposed change cannot replace its own reviewer instructions.

### Workers

Map current coder and reviewer settings to named worker roles with provider, binary, model and effort. Keep reviewer opt-in. Use coder settings for implementation, review fixes, conflict repair and archive work. Bind each to its own skill and existing coder response contract. Preserve project checks and original task context during repair. Review stays read-only and uses its reviewer contract.

### Per-issue coder settings for 0.0.12

Use existing GitHub issue labels so maintainers can choose settings during task decomposition. No Projects field or automatic label creation is required. An optional allowlist in local coder configuration defines permitted model and effort pairs for the selected provider. Omission disables label handling. A pair may explicitly allow an unset field to retain a CLI default.

Before dispatch, copy the configured coder settings for that issue. Match label prefixes and values case-insensitively against configured names, preserving canonical values for the CLI. Replace only the fields supplied and validate the resulting pair. For example, with `sonnet` and `high` configured, `effort:medium` requests `sonnet` and `medium`. Reject ambiguous, empty or disallowed requests before launching a coder. Identify the issue and invalid field in a diagnostic, continue selecting other work and reconsider corrected labels on a later poll.

Keep this binding through retries, quota pauses, review fixes and conflict repairs for the same assignment. A fresh assignment resolves labels again. Never pass raw label text to a shell or change the provider, binary, skill, reviewer, archive worker or another slot. Record the model and effort supplied to the CLI per attempt. Display omitted settings as CLI defaults and keep provider-reported usage separate.

### Repository commands

The factory configuration holds an optional `repository` block:

```json
{
  "repository": {
    "setup_commands": [["npm", "ci"]],
    "checks": [
      { "name": "test", "run": ["npm", "test"] },
      { "name": "lint", "run": ["npm", "run", "lint"] }
    ],
    "check_timeout": 600
  }
}
```

- `setup_commands` is an array of argument arrays.
- `checks` is an array of objects. `name` is a unique label. `run` is an argument array.
- `check_timeout` is a whole number of seconds from 1 through 86400. Zero or omission uses the default of 600. Any other value stops startup, `resume` and `archive`, as an invalid `coder_timeout` does. The limit applies to each setup command and to each check separately.

The host starts each program directly and never through a shell. Without declared checks the check step is skipped, and the log says so at startup.

#### Command source

The commands come only from the configuration file that the operator selects at launch. The factory reads that file once, at startup. `resume` and `archive` read it once when they start. A resume request that a running factory accepts uses the configuration of that factory. A later change to the file does not alter the commands of the current run.

The location of the file matters when it declares a command. The host resolves links in its path and compares the result with the worktrees of the repository:

- Inside a linked worktree, the configuration is refused. This covers the task worktrees that the factory manages and every other linked worktree of the repository, even one that lies inside the main checkout. Startup, `resume` and `archive` stop before any command runs.
- Inside the main checkout, the configuration is accepted, as [operations](../../../docs/operations.md#runtime-directory-and-worktrees) allows today.

The commands come from the file as it is on disk at startup. The factory does not check which branch the main checkout is on. The operator is responsible for that. A factory started from a main checkout that is switched to a pull request branch runs the commands of that branch. A merged change runs on the host at the next start that reads the updated file. Review it as code. A configuration without a `repository` block runs no host commands, wherever it is stored.

#### Coder permissions and prompt

For the Claude coder the host adds one rule, `Bash(<program> *)`, for the first argument of each check. The built-in list keeps file tools and Git inspection only. Each coder prompt for issue work lists the declared checks, so a skill need not repeat them.

A check is refused at startup when its program is `git` or `gh`. The comparison uses the name after the last `/` or `\`, ignores case and drops a final `.exe`. It is the same on every platform, so `/usr/bin/git` and `Git.exe` are refused too. A program that contains whitespace, a control character, a comma, a parenthesis or `*` is also refused, because it cannot form one exact rule.

The rule covers the declared program with any arguments. A launcher such as `env`, `sh`, `npx` or `make` can start other programs, including Git and `gh`. Declaring one widens the coder's access, and that is the operator's choice. The denied direct Git commands stay unchanged. These rules are not a security boundary or a sandbox. Setup commands and checks run the repository's own code with the operator's account, as the agent already does.

#### State before host commands

Before setup and before each run of the checks, the host confirms three facts:

1. The checkout is the registered worktree of the configured repository, on the expected branch. A detached HEAD is allowed in two cases only: for a new issue, and for the recheck of a [preserved fix](#host-check-step) at the exact saved SHA.
2. Its HEAD is the expected commit.
3. The issue has the approval that an agent launch needs now, for public and internal repositories.

This order also holds on recovery paths: explicit resume, Ready PR repair and idle repair after a restart. Today idle repair prepares the branch before it compares the head, and the approval check follows at the agent launch. Setup must come after both.

#### Setup

Setup runs once per worktree of issue work, before the first agent or check starts in it. Commands run in order. The first failure ends the attempt as a preparation failure. A quota retry in the same worktree does not repeat setup.

#### Files left by commands

Setup and checks can leave files. Git decides how the host treats them:

- Ignored files, such as `node_modules`, are allowed. With a `repository` block that declares a command, they do not count as uncommitted work when the host verifies a checkout, continues a coder session, aborts an untouched merge or releases a worktree. They are removed with the worktree. Without declared commands, ignored files count as they do today.
- Any other change, such as a new file that Git does not ignore or an edit of a tracked file, stops the step with an error that names the paths. It starts no check repair, whatever the exit code of the command was.

Modified, staged and untracked edits, unfinished Git operations and unpublished commits keep their present protection.

#### Host check step

The step covers issue work: publication of an issue PR and each push of a review fix, a CI fix or a conflict repair to it. The host commits the coder's edits, then runs every check in order on that commit. Each check has its own process group, the time limit and bounded output. The publication or push names the SHA on which every check passed. The existing rechecks of the PR, the head, mergeability and the failed CI run follow the checks, right before the write.

On recovery paths the host also reads the issue approval again after the checks pass and before it pushes a conflict repair or a CI fix. Idle repair rereads only the PR there today, so it would miss an approval that was revoked during a long check. Without a current approval, the host withholds the push and keeps the commits on their local branch.

Archive PRs are excluded. The host runs neither setup nor checks for a milestone or Feature archive, including later repairs of a milestone archive PR, and archive prompts do not list the checks. An archive changes only OpenSpec documents and has no issue approval, and a Feature archive forbids automatic repair.

A failed check starts a check repair: a coder turn with the check name and the end of its output. All checks then run again on the new commit. Two check repairs are allowed per publication or push. After that the host withholds the write and keeps the commits on their local branch. A repair before publication repeats the mergeability check. If that check leads to a new merge commit, the checks run again on it within the same budget.

- Conflict repair. An ordinary commit on top could leave the accepted paths and would break the rule of one merge with two ordered parents. The host therefore replaces the unpushed merge commit. It starts the same merge again from the same original head and pinned base, restores the contents of the rejected resolution and gives them to the coder. The accepted paths, the parents and the resolution verification apply again in full. The host made the replaced commit and never pushed it, so it does not count as unpublished work when the worktree is released. Check repairs do not use the conflict repair budget.
- CI fix. Check repairs belong to the CI attempt that produced the fix and do not use another one. When they are spent, that CI attempt fails and stays counted. Recovery then stops with a reason that names the check.
- Preserved fix on explicit resume. A resumed fix is saved under a ref, its worktree is released, and the push can happen later. The host therefore saves the passing result in the review record, with the exact fix SHA and the declared checks. Dispatch requires that result. If a record has no result for this SHA and these checks, such as a record of an older version, the host runs setup and the checks in a new registered worktree, detached at the saved SHA. The branch and the preserved ref stay in place, and no worktree holds the branch, which the push guard requires. The record pins this SHA, so a failure here starts no check repair. It withholds the push and keeps the record and the ref. A push that may already have landed is settled by readback alone, without checks.

#### Shutdown and quota pauses

- First signal. A running setup command is stopped, because its agent turn is not admitted yet. A check run after an admitted turn is part of its delivery and finishes within its limits. If a check fails, no check repair starts and the work is not published.
- Second signal. It cancels the running command. A canceled check is not a failed check and uses no check repair.
- Time limit. A check that reaches `check_timeout` is a failed check.
- Quota pause. It uses no check repair. In continuous mode the remaining budget survives the wait, and the host verifies the state again before it retries. `--once` and foreground resume stop as they do today.

#### Relation to other parts

The names follow `setupCommands` in the [Open Factory Spec](../../../docs/open-factory-spec.md). That spec has no field for checks. In a blueprint the check step is a host action.

Headless Antigravity review collects `AGENTS.md` and `openspec/config.yaml` only when the repository tracks them, so a repository without OpenSpec can use that reviewer.

### Repository footprint

A configured run needs no factory-owned repository files. Existing logs, locks and state stay outside the checkout. Normal issue work, PR publication and labels applied during processing remain possible. Archive only when enabled and applicable. A project without OpenSpec can use the default issue and review flow.

## Risks / Trade-offs

Embedded defaults change with the binary. Explicit overrides let repositories pin instructions. A missing explicitly configured path fails with an actionable diagnostic. A disabled reviewer or archive step does not require resolving its skill.

An existing Claude configuration loses `go`, `gofmt` and `golangci-lint` from the allowed commands until its operator declares checks. The startup log names the missing declaration. Host checks add their run time to every publication and push, and to a drain after the first signal. A service manager needs a longer stop timeout. A check that fails for a reason outside the change, such as a network outage, spends check repairs and can withhold a correct change. With declared commands, work that a coder leaves only in an ignored file is removed with the worktree.
