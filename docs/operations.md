# Operations Reference

This document describes what `dumb-factory` stores and enforces while it runs: the repository lock, the runtime directory, the run history, the dashboard and the overview of all factories.
For installation and configuration, see [tool-setup.md](./tool-setup.md). For internals, see [architecture.md](./architecture.md).

## Repository ownership

Only one factory runs for each GitHub repository among the processes that share one user state directory on one machine. The lock does not coordinate other machines or other users. In continuous and `--once` modes, the factory takes a nonblocking exclusive OS lock before it uses git, GitHub, worktrees or telemetry. It uses `flock` on Linux and macOS and `LockFileEx` on Windows.

| OS | Lock file |
|---|---|
| Linux | `$XDG_STATE_HOME/dumb-factory/<owner>/<repo>/factory.lock` (default `~/.local/state/...`) |
| macOS | `~/Library/Application Support/dumb-factory/<owner>/<repo>/factory.lock` |
| Windows | `%LocalAppData%\dumb-factory\<owner>\<repo>\factory.lock` |

- `<owner>` and `<repo>` are the lowercased `repo` value from the configuration. The checkout path, PID and slot do not matter. A second clone of the same repository is refused. The repositories `a-b/c` and `a/b-c` run side by side.
- A duplicate launch logs `another dumb-factory process already owns this repository` and exits with code `1` before discovery. Other lock errors (for example, an unwritable state directory) also exit with code `1`, but the log does not claim that another factory runs.
- The lock stays held until the workers stop and the runtime directory is removed. The OS releases it when the process exits or crashes, so no manual cleanup is needed. The lock file stays in place and holds the last owner's PID for diagnostics only. Child processes (git, `gh`, coders) do not inherit the lock.

### Status report from a duplicate launch

On contention only, the duplicate launch reads the owner's `state.json` once and prints the last observation to stderr: snapshot age, PID, uptime, busy and total slots, each slot's issue or archive with provider, stage and elapsed time, waiting PRs, and the dashboard address if enabled. It contacts no GitHub, starts no workers, binds no port and writes no files. Control characters are removed and text is length-bounded. Raw JSON, prompts and logs are never shown.

- A heartbeat at most 30 seconds old is recent. An older heartbeat adds a warning that the status may be stale. The duplicate still exits with code `1`.
- A draining owner is still the live owner. The report adds `The owner is stopping since <time>`. Start the factory again after the owner has stopped.
- A missing, unreadable, malformed, future-dated, stopped or other-repository snapshot is reported as `Status unavailable`, without details.
- The snapshot never decides ownership. A heartbeat or PID cannot override a held lock.

## Ready PRs and slots

In continuous mode without `max_open_issue_prs`, a PR keeps its slot until it is merged or closed, also after a restart:

- **Order.** The factory finds its open Ready PRs before it starts new issues and gives them slots. A PR with a confirmed conflict or a failed check that the factory can repair comes first. The others follow by PR number. While more PRs wait than slots are free, a slot stays free until the factory has read all of them again. This includes PRs whose hold the list of open PRs no longer shows. A confirmed repair does not wait for these reads.
- **More PRs than slots.** The remaining PRs wait under **Waiting PRs**. The factory reads each of them and updates [branches behind `main`](#branches-behind-main) at the [regular checks](#branches-behind-main). A repair waits for the next free slot. New issues start only when no such PR waits for a slot.
- **PRs for a person.** A Draft and a PR with `automation-stopped` or `needs-human-review` hold no slot. If such a label appears on a PR that waits for merge in a slot, or the PR returns to Draft, the PR leaves the slot. A worker removes its worktree first. If that fails, it keeps the slot and tries again at the next check. The factory notices a removed hold within `poll_interval`, and the PR waits for a slot again. If the list of open PRs shows no hold on such a PR before a new issue starts, the factory first reads the PR again. If three reads do not confirm that the hold is gone, other waiting PRs and new issues take the free slots. Such PRs do not keep idle actions from running. A PR continued with `resume` keeps its slot until merge or closure.
- **Failed reads.** If GitHub does not return the list of open PRs, the factory starts no new issues, logs `Ready PR recovery incomplete` and tries again every `poll_interval`. If single PRs stay unreadable after five attempts, the factory logs a warning and starts new issues. Until then free slots stay free. The factory keeps reading those PRs, and their issues stay claimed.

With `--once` the factory does not look for earlier Ready PRs before the batch, and a PR keeps its slot also while it waits for a person.

## Bounded Ready handoff

For a continuous trial, set `"slots": 2` and `"max_open_issue_prs": 3` in the existing configuration, then start the factory without `--once`. After a verified Ready handoff and successful worktree cleanup, the PR appears under **Waiting PRs** and its former slot can take another issue. A confirmed conflict or failed Actions check can bring the PR back into a worker slot for repair. The operator still decides when to merge.

When the log reports `open issue PR limit reached`, compare `prs` and `reservations` with `limit`. Manual and Draft PRs linked to issues count too. Compare time waiting for a slot, Ready-to-merge time and repair activity with the default run. See [trial measures](ready-pr-slot-analysis.md#what-to-measure-in-a-trial).

To roll back, stop normally with Ctrl+C, remove `max_open_issue_prs` or set it to zero, and restart. Open Ready PRs then [take slots](#ready-prs-and-slots) before new issues.

## Runtime directory and worktrees

Each process creates its own runtime directory under the OS user cache directory. If Go cannot resolve that directory, the process uses the OS temporary directory instead. By default, the factory creates its worktrees here, outside the primary checkout. Git stores their metadata in the repository's `.git` directory. `log_dir` and `--config` can point to any local path, including a path inside a repository. A configuration that declares [repository commands](#command-source) is the exception.

```text
<os.UserCacheDir()>/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/worktrees/
```

| OS | `os.UserCacheDir()` |
|---|---|
| Linux | `$XDG_CACHE_HOME` or `~/.cache` |
| macOS | `~/Library/Caches` |
| Windows | `%LocalAppData%` |

- The factory creates the runtime directory and the `worktrees/` directory with mode `0700`. Each issue gets `worktrees/issue-<N>`. An archive run gets `worktrees/archive-milestone-<M>`.
- A worker removes its worktree when its work ends, also after a failure, a timeout or a stop. Transcripts in `log_dir` stay.
- With [host-managed commits](tool-setup.md#host-managed-commits), cleanup retains dirty or unverifiable edit worktrees. The log names the path. Inspect `git status` and the diff, and save untracked files too, before you recover files. A retry can move the previous checkout into a `retained-*` directory beside the run directory, and an unfinished archive is preserved on a `work/retained-*` branch. A restart does not import these files. Retained worktrees use disk until you remove them with `git worktree remove <path>`, only on a clean, inactive checkout. A busy checkout, an unrelated local commit or a remote branch with an uncertain publication needs manual reconciliation: compare local and remote heads and check for an existing PR before you retry. `hold_failed_issues` avoids repeated failed attempts [after an agent launch](tool-setup.md#failed-issues).
- On exit, the process removes its own runtime directory except for retained worktrees and their parents. It never removes the directory of another process.
- At startup in continuous and `--once` modes, the factory runs `git worktree prune`. This clears stale worktree metadata. It does not delete runtime directories.
- A hard kill (`SIGKILL` or power loss) can leave a runtime directory behind. A later start does not delete it. Delete it by hand when no `dumb-factory` process uses it.

For worktree details, see [Runtime Directory & Worktrees](./architecture.md#runtime-directory--worktrees).

### MCP review attempt lifecycle

The Antigravity ACP review adapter uses ACP for the assignment and turn status and MCP for one typed verdict. The [Codex App Server reviewer](tool-setup.md#opt-in-codex-app-server-review) uses the same attempt files and `submit_review` tool, and its turn ends with a successful `turn/completed`. Headless review is the default. See [reviewer setup](tool-setup.md#opt-in-antigravity-acp-review) and [coder turns](agent-runtime.md#acp-coder-turns).

1. The host creates a private `attempt-<random-id>/` directory under its runtime directory, outside the checkout. Its `attempt.json` binds the repository, issue, run, role, attempt ID, review round and the base and head SHAs. The host registers its own executable as an MCP server for this session only.
2. The harness launches `dumb-factory mcp --issue <N>` as a child. The child bypasses factory setup, repository locking and GitHub access, and opens no listener. It speaks JSON-RPC over stdio, one UTF-8 line per frame (at most 1 MiB). It supports MCP revisions 2025-11-25 and 2026-07-28.
3. A reviewer can call only `submit_review` (verdict, summary and comments with file, line, severity and text). Only a child that is assigned the coder role exposes `submit_result`. Invalid arguments leave the attempt open. The child writes the validated record to `result.json` atomically, and a duplicate or competing call cannot replace it.
4. After ACP reports `end_turn` and the child exits cleanly, the host validates the record again (owner, size, identity, schema), removes the attempt files and only then releases the verdict to the usual head and revision checks.

On cancellation, timeout, permission denial or failed turn, the host stops the children and cleans up the attempt. A missing, malformed or stale record, an unsafe path or a cleanup error blocks publication. Console output cannot supply a missing verdict. If the adapter cannot call its tool unattended, the attempt fails without switching transports or replaying the turn. Invalid `submit_review` arguments that the host denies count as a [rejected answer](#rejected-reviewer-answers). Confirmed quota exhaustion takes precedence over a missing record. Recovery uses a fresh attempt ID for the same logical round. A restart never adopts a leftover result.

### Rejected reviewer answers

The host rejects a reviewer answer that it cannot read or that contradicts itself. Examples are text without the review JSON, a missing field, or an `approve` verdict with a `critical`, `major`, `minor` or unknown severity. The severity `nit` counts as `suggestion`, in any letter case.

- **New attempt.** After the first rejected answer the host checks the PR again and runs the reviewer once more. The new attempt stays in the same review round. A provider usage limit during it pauses the review as usual and does not use up the attempt.
- **Second rejection.** The PR stays in Draft with `automation-stopped`. The comment and the log give the reason `the reviewer answer was rejected twice as contradictory or unreadable`. The log also has the bounded cause.
- **Shutdown.** If a shutdown has started when the first answer is rejected, no new attempt starts and the PR is not handed off. Run `resume --pr <number>` to repeat the review.
- **Resume.** A resumed review also repeats a rejected answer once. Each `resume` has its own new attempt, whatever happened in an earlier run. After a second rejection the command fails and the PR keeps its state.

A timeout, a start failure, a failed process, an error that the provider reports, an empty output and a failed cleanup of an ACP attempt are not rejected answers. They stop the review without a new attempt, also when they occur together with an invalid answer.

### Failed GitHub reads after a review

The host reads the PR from GitHub again before it posts a review and before it marks an approved PR Ready. If the read fails, the host repeats its checks of the local checkout, the reviewed base and the PR up to 3 times, with waits that end within 7 seconds of the first failure. It repeats reads only. A successful read that shows another head, a hold or any other ineligible state stops the promotion at once and the log gives that reason. After an approval, the host also fetches `origin/main` before each repeated read. It stops the promotion if `main` moved after the conflict check. A failed fetch counts as a failed read.

- **Recovered.** The review continues in the same round. The reviewer does not run again.
- **Still unreadable.** The host leaves the PR unchanged. The log gives the reason `the pull request could not be read from GitHub, so the reviewed commit was not verified` and the next step.
- **Next step after an approval.** This applies once the host has tried to post the approval. The record keeps the approval and `resume` does not apply, even if the comment request failed and the PR shows no review comment. Check the PR on GitHub. Mark it ready for review by hand only if its head and its base on `main` are the reviewed ones and it is a Draft without a hold label or a merge conflict. The log gives the reviewed commit and base. A review that recorded no base, such as a headless Antigravity review, cannot be compared. In that case and in any other case, inspect the PR first.
- **Next step for reads that failed before the host tried to post the review.** The result is not saved. Run `resume --pr <number>` to repeat the review.
- **Local checkout.** If the local checkout cannot be verified before a repeated read, the host stops with the reason `the local commit could not be verified as the published Draft head`. It writes nothing to a PR that it did not repair.
- **Repaired PR.** The factory may have returned a Ready PR to Draft for a repair. Once the host has tried to post the approval, an unreadable PR also stays unchanged, even if the comment request failed. The approval is kept in a local record, and there is no handoff comment or label. If the PR is unreadable before that attempt, the host tries to hand the Draft over with a comment and `automation-stopped`.

### ACP review recovery and rollback

- **Technical stop.** A permission denial, timeout, missing submission, dirty checkout or revision drift invalidates the attempt. An approval with skipped or truncated evidence fails with `incomplete ACP inspection`. The eligible PR stays in Draft, and the factory can post the reason and apply `automation-stopped`. Inspect the round, attempt and failure phase in run history. See the [qualification results](agy-acp-native-review.md).
- **Resume.** After you address the cause, run `dumb-factory resume --pr <number>` for an eligible Draft. See [Resume an interrupted review](#resume-an-interrupted-review). A confirmed quota pause in continuous operation keeps the logical round for a fresh attempt. Foreground resume and `--once` stop without waiting. Leave human holds and ambiguous effects for manual handling.
- **Roll back.** Set `reviewer.transport` to `headless` or remove the field. Restart the factory with that configuration, or use it for foreground resume while the repository lock is free. The factory never replays a paid ACP turn on another transport. Headless Antigravity needs the complete prompt to fit within 1 MiB. If it does not, keep the Draft for human review.

### App Server review recovery and rollback

- **Technical stop.** An unverified prerequisite, a timeout, a missing or invalid `submit_review` call, a failed turn, a dirty checkout or a changed head, base or Draft state invalidates the attempt. No verdict is posted. The eligible PR stays in Draft, and the factory can post the reason and apply `automation-stopped`. The review step in run history shows the round, attempt and `failure_phase`.
- **Rejected tool call.** The error `failed tool call` ends with one category: `approval required`, `MCP error <code>`, `unclassified call error`, `submission rejected by the MCP server`, `no successful completion status` or `unexpected acknowledgement`. It does not include the reply text.
- **Surviving process.** If the host cannot verify that the Codex processes stopped, it holds the worktree. Stop the remaining processes before you reuse the checkout.
- **Resume.** After you address the cause, run `dumb-factory resume --pr <number>` for an eligible Draft. The resumed review is a fresh App Server attempt in the same round. See [Resume an interrupted review](#resume-an-interrupted-review).
- **Roll back.** Set `reviewer.transport` to `headless` or remove the field. Restart the factory or run `dumb-factory reload` for a running one. `dumb-factory switch reviewer --transport headless` rolls back a running factory until its next restart or `reload`. A review that already runs keeps its transport. The factory never replays an App Server turn on another transport.

### Qualify a Codex App Server reviewer

This trial uses real provider calls and GitHub writes. Stop it at any boundary that you cannot verify and roll back.

1. Prepare the [private first-run repository](first-run.md#prepare-a-trial) with one labelled issue, one slot, lifecycle actions disabled, a provider spending limit and a separate configuration file with a headless coder and the [App Server reviewer settings](tool-setup.md#opt-in-codex-app-server-review). Record the factory version, the `codex --version` output and the platform.
2. Commit a small workflow skill and review skill on the fixture's `main`. For example, ask for a new `sample.txt` that contains `alpha`, and have the reviewer request a second line `beta` before it approves.
3. Run `dumb-factory --config /absolute/path/to/trial.json --once --slots 1` from the clone. Expect one Draft, a review comment on that head, a headless fix commit, a review of the new head and one Ready transition.
4. In `run.json`, each review step has `transport` `app-server`, the effective `model` and a `codex` object. The object has its own `attempt_id`, the CLI `version`, the effective `effort`, a `skill_digest`, `total_tokens` and no `failure_phase`. The worktree stays clean after each review. A refused setting, an extra MCP server, a writable sandbox, a verdict without `submit_review` or an unexpected publication fails the trial.
5. To qualify interruption, run a second disposable issue and press Ctrl+C twice while its review runs. Expect no verdict comment and no Ready transition, no remaining `codex` process and no attempt directory in the runtime directory. Then run `resume --pr <number>` with the same config. Expect a fresh attempt in the same round. The interrupted review has no publication authorization, so `resume` saves the new verdict as local evidence only, posts nothing and ends with an `unsettled` refusal. The PR stays in Draft. A second `resume` starts no reviewer and ends the same way. Outside a trial, such a PR needs a person.
6. To qualify publication after recovery, run a third disposable issue and make its review stop with `automation-stopped` after a reviewer failure. For example, add an `mcp_servers` entry to `config.toml` in `CODEX_HOME` before the review starts. Remove the entry, then run `resume --pr <number>`. Expect a fresh attempt in the same round and [one publication of its verdict](#review-records).
7. Record the versions, platform and outcome without prompts, model output or session contents. Then remove issue eligibility, close the test PRs, stop the factory, delete the disposable repository, clone and configuration, and revoke test credentials.

### ACP coder recovery and rollback

Cancellation, timeout and quota interruption invalidate the active turn. The host bounds shutdown and reaps the coder before it releases the worktree. A tool acknowledgement alone cannot authorize a commit or push. The coder step in `runs/<run-id>/run.json` shows the attempt, `fresh` or `reused` continuation, permission counts, failure phase and reported usage. Shared history excludes raw frames, credentials and tool arguments.

| What you find | How to proceed |
| --- | --- |
| Implementation stopped before a PR | Inspect the logged worktree with `git status` and `git diff`, and open untracked files separately. Compare the local branch, remote head and open PRs before you retry the issue. |
| Fix interrupted on a clean, eligible Draft | From the target clone, run `dumb-factory --config /absolute/path/to/trial.json resume --pr <number>` with the run's real config. A fresh process rebuilds the assignment from the checkpoint, keeps the logical round and uses the lower of the recorded and configured round limits. |
| Verified quota interruption | Continuous operation gates calls across the provider and can retry the fix after fresh verification. `--once` and foreground resume stop on exhaustion. See [Provider quota pauses](tool-setup.md#provider-quota-pauses). |
| Preserved commit, dirty checkout, changed head, human hold or uncertain write | Inspect the preserved ref or worktree and compare it with the checkpoint and PR history. A proven completed fix proceeds to the next authorized step. A pending push, comment or Ready write needs positive readback. If proof fails, leave the Draft and the evidence for manual handling. |

To roll back, stop the owner and reconcile interrupted attempts first. Set `coder.transport` to `headless` or remove the field, then start the factory for new work. The reviewer keeps its own transport. There is no automatic headless replay of a failed ACP turn.

### Qualify an installed ACP coder

The offline [CLI fixture](../acp_coder_e2e_test.go) covers continuation, interrupted fixes and incomplete submissions (`go test -run '^TestACPCoderCLI$' .`). The operator trial below uses real provider calls and GitHub writes.

1. Prepare the [private first-run repository](first-run.md#prepare-a-trial) with one labelled issue, one slot, lifecycle actions disabled, a provider spending limit and a separate configuration file with the [ACP coder and headless reviewer settings](tool-setup.md#opt-in-antigravity-acp-coding). Record the factory and harness versions.
2. Commit a small workflow skill and a headless review skill on the fixture's `main`. For example, ask for a new `sample.txt` that contains `alpha`, and have the reviewer request a second line `beta` before it approves. This forces one real fix.
3. Run `dumb-factory --config /absolute/path/to/trial.json --once --slots 1` from the clone. Expect one Draft and one host commit, a review comment on that head, a second host commit with the requested line, a review of the new head and one Ready transition.
4. In `run.json`, the implementation step is `fresh` and the fix step is `reused`, with the same session ID and different attempt IDs. Check the effective model and effort and any usage. An unsupported setting, denied permission, unconfirmed submission or unexpected publication fails the trial.
5. To qualify restart, run a second disposable issue and press Ctrl+C twice as the fix begins. Then run `resume` for that PR with the same config. Expect a fresh coder attempt, the original round budget and a single publication of each effect. If partial edits or an uncertain effect prevent proof, recovery must stop and keep them.
6. Afterwards remove issue eligibility, close the test PRs, stop the factory, delete the disposable repository, clone and configuration, and revoke test credentials.

## Repository commands at run time

The `repository` block of the configuration declares setup commands and checks. See [Repository commands](tool-setup.md#repository-commands) for the fields and the coder permissions. This section describes when the host runs them and what happens when they fail.

### Command source

The factory reads the configuration file once, at startup. `resume` and `archive` read it once when they start. A resume request that a running factory accepts uses the configuration of that factory. A later edit of the file, or a pull request that changes it and merges, does not change the commands of the current run. The change takes effect at the next start that reads the file.

Where the file lies matters when it declares a command. The factory resolves links in the path and compares the result with the worktrees of the repository:

- **Inside a linked worktree.** Startup, `resume` and `archive` stop with exit code `1` before any command runs. The error starts with `configuration with repository commands is inside a linked worktree` and names the path. This covers the task worktrees of the factory and every other linked worktree of the repository, also one inside the main checkout.
- **Inside the main checkout.** The configuration is accepted. The factory runs the commands as the file stands on disk at startup. It does not check which branch the main checkout is on. A start from a main checkout that is switched to a pull request branch runs the commands of that branch.
- **Outside the repository**, for example the default `~/.config/dumb-factory/config.json`, the configuration is accepted.

Commands in a file inside the main checkout run on the host with your account. Review every change to them as code before you merge it and before you start the factory on a branch that contains it. A configuration without a `repository` block runs no host commands, wherever it lies.

### State before host commands

Before setup and before each run of the checks, the host confirms that the checkout is the registered worktree of the repository on the expected branch, that its HEAD is the expected commit and, for public and internal repositories, that the issue still has the [approval](first-run.md#public-issue-approval) that an agent launch needs. If one of them fails, no command runs and nothing is published or pushed. Explicit resume, Ready PR repair and idle repair after a restart follow the same order.

### Setup

Setup commands run once per worktree of issue work, before the first agent or check in it. This includes the worktrees of explicit resume and of repairs of a published PR. They run in order. The first failure or exceeded `check_timeout` ends the attempt before an agent starts, and the log line `setup command output` holds the end of the output. A quota retry in the same worktree does not run setup again. Archives run no setup.

### Host check step

With `repository.checks`, the factory asks the coder to format changes, run focused tests where possible and leave the listed checks to the host. The coder still runs required checks outside that list. Without declared checks, the coder remains responsible for the full suite. Archives keep their own verification rules.

The host runs the checks for issue work: before it publishes an issue PR, and before each push of a review fix, a CI fix or a conflict repair to it. It commits the coder's edits, then runs every check in order on that commit. Each check runs in its own process group with `check_timeout` and keeps the last 64 KiB of its output. The log names each `check passed` or `check failed`. The publication or push sends exactly the SHA on which every check passed. The existing checks of the PR, the head, mergeability and the failed CI run follow, right before the write. On recovery paths the host reads the issue approval again after the checks pass and before it pushes a conflict repair or a CI fix.

The host retries only the affected check when the OS cannot start it with `EAGAIN` or `ETXTBSY`, or when `golangci-lint run` exits with code 3 and reports only `parallel golangci-lint is running`. The host waits 1 second before the first retry and 5 seconds before the second. Before each retry it verifies the checkout, the same SHA and any required issue approval. Shutdown stops the wait. If the check remains blocked, the host withholds the write. These retries use no coder turns or check repairs.

Other nonzero exits and checks that reach `check_timeout` start a check repair. The coder receives the check name, its command and the end of its output. The host commits the repair and runs all checks again on the new commit. Each publication or push allows two check repairs. A repair before publication repeats the mergeability check, and a conflict merge that follows is checked within the same two repairs. A check repair after a conflict merge replaces the unpushed merge commit and keeps the [conflict limits](architecture.md#conflict-recovery-during-publication-and-merge-waiting). It does not use the conflict repair budget.

When the repairs are spent, the host withholds the write and keeps the commits on their local branch:

| Work | Outcome after two failed check repairs |
|---|---|
| Issue publication | No PR. The run fails with `withholding publication: host checks did not pass`. Continuous mode retries the issue after `poll_interval`, unless [`hold_failed_issues`](tool-setup.md#failed-issues) holds it. |
| Review fix | No push. The factory escalates the eligible Draft with a comment and `automation-stopped`. |
| Conflict repair | No push. The factory escalates the PR: the conflict resolution did not pass the declared repository checks. |
| CI fix | No push. The CI attempt fails and stays counted. Recovery stops with a [handoff](#failed-github-actions-checks) that names the check. |
| Preserved fix on `resume` | No push. The record and the preserved ref stay. See below. |

A check that leaves a change Git does not ignore, a state that cannot be confirmed before a check, or a revoked approval stops the step at once and starts no check repair.

A preserved fix that `resume` pushes later needs a passing result for its exact SHA and the declared checks. The host saves that result in the [review record](#review-records) when the checks pass. If the record has no such result, for example because an older version wrote it or the checks changed, the host runs setup and the checks before the push in a new worktree detached at that SHA. A failure there withholds the push and starts no check repair, because the record pins the SHA. A push that may already have landed is settled by readback alone, without checks.

### Files left by commands

Git decides how the host treats files that setup and checks leave in a worktree:

- **Ignored files**, such as `node_modules` or a build directory. With a `repository` block that declares a command, they do not count as uncommitted work when the host verifies a checkout, continues a coder session, advances a checkout to an [updated branch](#branches-behind-main), aborts an untouched merge or releases a worktree. They are removed with the worktree. Work that a coder leaves only in an ignored file is removed too. Without declared commands, ignored files count as uncommitted work, as before.
- **Any other change**, such as a new file that Git does not ignore or an edit of a tracked file, stops the step with an error that names the paths, whatever the exit code. No agent or check repair starts, and nothing is published or pushed. Add build output to `.gitignore`.

Other modified, staged and untracked files, unfinished Git operations and unpublished commits keep their protection, and the host retains such a worktree as before.

### Archives

The host runs neither setup nor checks for Milestone and Feature archives, including later repairs of a Milestone archive PR. Archive prompts do not list the checks. An archive changes only OpenSpec documents and has no issue approval.

### Shutdown and quota pauses

- **First signal.** A running setup command stops, and no agent starts. Checks after a finished turn are part of its delivery and run within `check_timeout`. If a check fails, no check repair starts and nothing is published. The log names the check and the local branch. If every check passes, the result is delivered as usual.
- **Second signal.** It cancels the running command. A canceled check is neither a pass nor a failure and uses no check repair.
- **Quota pause.** It uses no check repair. In continuous mode the remaining repairs survive the wait, and the host verifies the state again before it retries. `--once` and foreground `resume` stop as for any [quota exhaustion](tool-setup.md#provider-quota-pauses).

## Failed GitHub Actions checks

While it waits for a Ready factory PR to merge, the host checks completed `pull_request` workflows for the same repository, branch, PR and head. After a restart, the factory continues with its [open Ready PRs](#ready-prs-and-slots). A pending run, an unrelated workflow, missing approval or a human hold does not start a fix. External checks and push-only workflows are outside this loop.

- **Failed steps.** The coder receives the job and step names and up to 8 KiB of failed log output as untrusted evidence. Keep secrets out of CI output. The host verifies the checkout and PR again before it pushes. With review enabled, an issue PR returns to Draft before the push and passes internal review again.
- **Review after a CI fix.** The new commit needs its own approval. The reviewer starts at round 1 with the usual limit and checks the full change, including the repair. The prompt includes the failed run, job and steps, the repair commit and recent review excerpts when available. It excludes the failed log.
- **Review history.** The factory keeps up to 20 entries per issue PR in `review-records/history-<N>.json`. It reuses them across restarts only for the same repository, issue, PR, branch and commit. A missing or unreadable file leaves the full review in place. This file cannot authorize `resume` or mark a PR Ready.
- **Infrastructure failures** without a failed step: the host can rerun failed jobs. A billing restriction, or a job that never started and whose annotations cannot be read, needs the operator. The factory never changes billing settings. `gh` needs Actions read access for diagnosis and write access for reruns.
- **Budget.** Three attempts per PR across pushes and restarts. A coder invocation or a workflow rerun uses one. Review and merge-conflict budgets are separate. The [check repairs](#host-check-step) of a CI fix belong to its attempt and use no other one. When they are spent, the attempt fails and recovery stops.
- **After the push.** GitHub can show the previous head for a moment after the factory pushed the fix. The factory reads the PR again up to three times and starts the last read about seven seconds after the first unsuccessful one at the latest. The first shutdown signal ends the wait and leaves the Draft for `resume`. The second signal cancels it. If GitHub still shows the previous head, the factory stops without a review of the fix. If someone else moved the head, it stops at once: it no longer pushes, reviews or marks the PR Ready, and writes only the comment and label described below.
- **Stop after the push.** The factory posts the reason on the Draft and applies `automation-stopped`, so the PR appears in [PRs that need you](dashboard.md). An approved repair whose PR then stays unreadable is an exception, see [Failed GitHub reads after a review](#failed-github-reads-after-a-review). It also does this if a usage limit stops the review of the fix under `--once`, or if the first shutdown signal stops the work and `resume` has no saved state to continue from. A head that someone else moved does not prevent the comment. If the head moves again after the comment, the factory does not add the label. If the PR cannot be read before the comment or before the label, the factory repeats that read within the same limits. It writes nothing to a PR that is closed, merged, held or marked Ready by a person. If the PR has a background monitor, its claim on the issue must also be confirmed. A conflict repair of a Ready PR follows the same rules.

On exhaustion or unsafe recovery, the factory records a handoff in `ci/pr-<number>.json` next to the repository lock, logs `CI recovery needs managing session`, and tries to comment and apply `automation-stopped` after it rechecks ownership. The record holds the PR, head, run ID, workflow attempt, recovery count and reason, and no CI logs. Removing the label does not reset the local budget. Resolve the cause before you clear the hold.

## Branches behind main

GitHub can require a branch to be up to date before merge. The setting is **Require branches to be up to date before merging** in a ruleset or in classic branch protection. The setting has no effect in a ruleset without a required status check. If `main` has an effective rule, the factory updates its Ready PR when the branch falls behind, in place of the **Update branch** button. Otherwise the factory leaves the branch unchanged.

- **Which PRs.** An open Ready factory PR that waits for merge: in a slot, in the background, or found by idle reconciliation. It does not matter whether other slots are busy or the factory [restarted](#ready-prs-and-slots). This includes PRs continued with `resume` and Milestone archive PRs. The branch must be in the same repository, target `main` and still have the head that the factory published. A Draft, a PR with `automation-stopped` or `needs-human-review` and a PR with a foreign head stay unchanged. An issue PR must also remain the only open PR that claims its issue unless the worker that opened it still waits for its merge.
- **Unreadable rule.** GitHub shows classic branch protection only to repository administrators. If the factory cannot read the rule, it leaves the branch unchanged. It logs `cannot read whether main requires up-to-date branches` once for each reason. Use a ruleset, which needs only read access, or give the `gh` account admin access.
- **Timing.** Regular checks of a waiting PR run every `poll_interval`, but not more often than every 10 seconds. The factory also reads a PR at once when a slot becomes free, before a repair starts and when the list of open PRs no longer shows its hold. After its own push it reads the PR again within seconds while GitHub still shows the old head. The factory reads the rule again after 10 minutes if `main` requires up-to-date branches. If not, or if the rule cannot be read, it reads the rule again after 30 seconds. It sends up to three requests for the same head and `main` commit and then waits 10 minutes. A temporary API error does not escalate the PR.
- **Result.** The new commit starts CI again. CI and conflict recovery continue on it. The update starts no agent, takes no slot and uses no conflict repair.
- **Restart.** The factory does not save its update requests. After a restart it accepts the head that it first reads from GitHub, so an update that landed before that needs nothing. If an update from before the restart lands later, the factory treats it as an external change and leaves the PR to a person.
- **Conflict or foreign change.** A branch that conflicts with `main` goes to conflict repair. The factory treats a head as an external change if anyone else moved it, including with the **Update branch** button. The commit must be created and signed by GitHub, come from the `gh` account that sent the request and date from the time of that request. If you switch the active `gh` account, the next request waits until the previous one can no longer land, about a minute. A person who uses the button with the same account within a minute of such a request cannot be told apart.

## Milestone completion retries

With `auto_close_milestone` enabled, a failed attempt to complete a release Milestone leaves it open and delays the next attempt. Failures include a failed archive coder or PR publication, an archive PR closed without merge, OpenSpec changes that remain after the archive, a failed refresh and a failed closure.

- The first failure delays the next attempt by `poll_interval`. Each further failure doubles the delay, up to one hour. A `poll_interval` above one hour is used unchanged. Each Milestone has its own count. The warning log shows `consecutive_failures` and `cooldown_until`.
- The count resets when the factory closes the Milestone, or when it is closed by hand, renamed away from `release/` or deleted. A reopened Milestone is tried at once. A failed listing, a canceled attempt, a quota pause and an ineligible Milestone change nothing.
- After 5 consecutive failures the release shows as escalated in the [dashboard](dashboard.md). Retries continue.
- The count is kept in memory. To retry at once after you fix the cause, restart the factory.

## Archive plan comparison

With `compare_archive_plans`, `auto_close_milestone` and `auto_archive_openspec` enabled, the factory compares each new archive commit with an archive plan computed in Go. The setting defaults to `false`. The comparison only observes. It applies no plan, starts no agent and changes no publication, conflict repair, merge wait or Milestone closure.

The comparison runs once per archive run, after the host verifies the coder's checkout and before it publishes the PR or repairs a merge conflict. The factory reads Git objects from the repository root:

1. It reads the base commit of the archive worktree and plans the archive for the date and change list of the prompt that produced the commit.
2. It compares the plan with the full diff from that base to the host commit, without rename detection. It checks every path, including paths outside `openspec/`, and the Git mode and bytes of each file.

Reading and planning share one 10-second deadline and fixed limits on Git output, object counts and planner work.

### Recorded outcome

The archive run stores the result as `archive_comparison` in `runs/<run-id>/run.json`. The log line `archive plan comparison` shows the same fields. A run keeps its first outcome. The dashboard and `tasks.json` do not show it.

| Field | Content |
|---|---|
| `outcome` | `match`, `mismatch`, `unsupported`, `invalid`, `unavailable` or `skipped`. |
| `milestone_number` | The release Milestone. |
| `feature_number` | The Feature of a [Feature archive](#archive-a-completed-feature). A record has either `milestone_number` or `feature_number`. |
| `base_sha`, `archive_sha` | The base commit and the host commit, when known. |
| `resumed` | `true` when a quota pause interrupted an earlier coder attempt and the coder continued in the retained worktree. |
| `differences` | Paths that differ. Each path counts once. Only `mismatch` has counts. |
| `missing`, `unexpected` | Planned paths that the commit lacks, and changed paths that the plan lacks. |
| `content`, `mode` | Paths with different bytes, and paths with a different Git mode. A path can count in both. |
| `reasons` | Up to 8 sorted reason codes. |

The record holds no file contents, paths, issue text or commit messages.

| Outcome | Meaning | Reason codes |
|---|---|---|
| `match` | The commit equals the plan. | none |
| `mismatch` | At least one path differs. | none |
| `unsupported`, `invalid` | The Go planner rejected the input: it does not support the content, or the input is not a valid OpenSpec archive. | Planner diagnostic codes, such as `unchecked-task` or `destination-exists`. |
| `skipped` | The attempt cannot be bound to one commit on its base. | `missing-commit`, `checkout-mismatch`, `parent-mismatch`, `plan-identity` |
| `unavailable` | The comparison did not finish. | `canceled`, `drain`, `deadline`, `work-limit`, `object-unavailable`, `read-failed`, `comparison-failed`, `panic` |

### Scope and limits

- **Reused archive PRs.** When the factory continues with an open archive PR, either at the start or after a quota pause, it reads no snapshot and records no comparison.
- **Failed attempts.** A failed or interrupted coder run, or a refused publication, records no comparison.
- **Resumed attempts.** After a quota pause the comparison uses the date and change list of the final prompt, even if the date or the list changed. Count resumed runs separately when you report match rates. In `--once` mode a quota pause fails the archive, so no resumed attempt exists.
- **Before repair.** The comparison covers the commit before conflict repair. A later repair or a push outside the factory can change the merged tree.
- **Mode differences.** In a checkout with `core.filemode=false`, a moved file can lose its executable bit. The record counts this as a `mode` difference.
- **Shutdown.** A cancellation or a drain during the comparison records `unavailable` with `canceled` or `drain`.

## Run history and recovery

After it takes the lock and before the first dispatch, the factory starts one telemetry writer for the repository. Every worker slot, review round, fix, conflict repair, merge wait and archive sends updates to it. The writer stores them next to `factory.lock`, under `<owner>/<repo>/` of the state directory. Directories use mode `0700` and files use mode `0600`.

| File | Content |
|---|---|
| `runs/<run-id>/run.json` | Versioned summary of one run: issue or archive identity, milestone, slot, branch, PR, stage, status, timestamps and steps. An archive run can add an [archive plan comparison](#archive-plan-comparison). |
| `runs/<run-id>/events.jsonl` | Timestamped stage, progress and step events of that run. |
| `provider-events.jsonl` | Sanitized provider quota transitions (`paused`, `deadline_extended`, `probe`, `recovered`) with the affected slots. |
| `state.json` | Heartbeat snapshot of the process, its status, folder, slots, waiting PRs, PRs that need a person, tool versions and current UTC day. Refreshed every 10 seconds, also while idle or draining. See [State snapshot](#state-snapshot). |
| `reviews.json` | Cached human review times per PR and commit. See [Human review times](#human-review-times). |
| `releases.json` | Cached GitHub Releases, `release.yml` publication attempts and release milestones, with coverage per source. |
| `limits.json` | Last reading of the provider limit windows with its observation time. |
| `tasks.json` | One record per finished issue task. See [Task records](#task-records). |
| `daily.json` | Versioned factory running time, slot time, agent usage and observed provider limit use for the latest 90 UTC days with data. See [Daily records](#daily-records). |
| `dashboard.html` | Offline dashboard. See [Dashboard](dashboard.md). |
| `review-records/`, `ci/`, `resume-mailbox/`, `control-mailbox/` | Review checkpoints, CI recovery handoffs, the resume mailbox and the published agent settings of a running factory. See [Review records](#review-records), [Failed GitHub Actions checks](#failed-github-actions-checks), [Resume admission mailbox](#resume-admission-mailbox) and [Agents of running factories](#agents-of-running-factories). |

- **One run per attempt.** Each attempt on an issue has its own run ID, including a retry and a reused slot. A run moves through the stages `preparing_worktree`, `coding`, `publishing_pr`, `reviewing`, `fixing`, `waiting_merge` and `archiving`, and ends in stage `completed`, `escalated` or `failed`. The `status` is separate: `running`, `succeeded`, `failed`, `escalated` or `interrupted`. A run in stage `completed` has status `succeeded`. A run that a shutdown stopped, or that the next start found unfinished, has status `interrupted` and keeps its last stage. The failure cause tells them apart: `shutdown` or `interruption`.
- **Slot assignments.** A run summary keeps its original `slot`. The optional `slot_transitions` array records a timestamp and a `slot`. Zero releases the slot for background waiting. A positive number assigns a slot for repair or for waiting.
- **Steps carry identifiers.** Every harness invocation is a step with `blueprint_id` (`builtin-issue` or `builtin-archive`), `stage_id` (`implementation`, `review`, `fix`, `conflict-repair`, `archive`, `merge-wait`, `setup`, `check` or `check-repair`), `worker_id` (`coder`, `reviewer` or `host`), a one-based `attempt` and the review `round`. Waiting for the merge, each [setup command](#setup) and each [check](#host-check-step) are `host` steps. A check repair is a `coder` step.
- **Quota pauses** never end a run. The first invocation after a pause is a new attempt of the same stage and round. The wait is stored as `wait_ms`, separate from `duration_ms`.
- **Unknown is not zero.** Tokens, cost and turns that a provider does not report stay unknown. Aggregates show how many invocations were measured out of those eligible.
- **Codex App Server attempts.** A [Codex reviewer](tool-setup.md#opt-in-codex-app-server-review) can select this transport. App Server coding is planned. Its steps have `transport` `app-server`, the effective `model` and a `codex` object. The object holds `attempt_id`, hashed `thread_id` and `turn_id`, the CLI `version`, the effective `effort`, the `skill_digest` of a review's supplied procedure, `prompt_bytes`, `total_tokens` and the `failure_phase` of a failed attempt: `launch`, `thread`, `inventory`, `turn`, `shutdown` or `submission`. Each `tools` entry counts starts (`started`) and outcomes (`completed`, `failed`, `declined` or `unknown_outcome`) for one kind. The supported kinds are `commandExecution`, `fileChange`, `mcpToolCall`, `dynamicToolCall`, `collabAgentToolCall`, `webSearch`, `imageView` and `other`. A matching completion with a missing or unrecognized status increments `unknown_outcome`. The progress note shows the kind and state, such as `fileChange completed`. A retry starts without the previous attempt's note. Token counts are the thread's cumulative totals for the one turn. A counter that regresses or is invalid stays unknown, and cost stays unknown. While the turn runs, the active step shows the model, the `codex` object, the usage and the `command_time` observed so far. It updates when the attempt enters a new phase, the turn starts, a tool item starts or ends, or usage changes. During cancellation, the host still counts usage for the verified turn and rejects late submissions. Its `command_time` is `partial` while a command runs. The final report replaces them once. Failed, canceled and interrupted attempts keep their counts, including a step that recovery after a crash marks `interrupted`. `command_time` covers the turn's `commandExecution` items. Each item is timed from the arrival of its events, including events that arrive before the turn is confirmed. A rejected start or completion of a command marks it `partial`. Prompts, commands, tool arguments, output, model text and error messages stay out of history.
- **Command time.** Claude and Codex event streams provide `command_time` for each step. Its `tests_ms`, `checks_ms` and `other_ms` fields count overlapping time once in that order. `test_commands` counts paired test calls, including failed calls. `partial` is true when a command event is missing or unreadable. A measured step with no commands records zeros. Older steps and transports without command events omit the field.
- **Recovery after a crash.** At startup the factory reads the stored summaries once. Unfinished runs get status `interrupted` and are not shown as active slots. An incomplete final event line is ignored, and an unreadable summary is skipped with a warning. Earlier provider pauses stay as history, but a restarted factory probes the provider itself.
- **Telemetry never blocks work.** The writer uses a bounded queue. If storage fails or the queue fills, the factory logs a warning (once per failure streak) and keeps processing issues. If telemetry cannot start, it logs `telemetry disabled` and runs without history. A run's final summary has its own reserve. If that reserve is full, the factory logs `terminal reserve full`, and the run can stay `running` until the next start marks it `interrupted`.
- **Shutdown.** The workers stop first. Then the writer stores every accepted update and publishes a final `stopped` snapshot. Only after that, the factory removes the runtime directory and releases the lock. The wait for the writer is bounded (10 seconds). If storage is stuck, the factory logs `telemetry did not drain before shutdown`, removes the runtime directory and waits up to 5 more seconds. A second signal skips or ends this final wait. If the writer finishes in that time, the factory logs `telemetry finished during the final wait before exit` and releases the lock. Otherwise it logs `telemetry was cut short` and exits, and the operating system frees the lock with the process. Then the last updates and the `stopped` state can be missing. The next start marks unfinished runs as `interrupted`. The exit code does not change. `resume` and `archive` behave the same way.

### Change sizes

The factory records added and deleted lines in `run.json` under `change_sizes` and in `change_size` events. It records these after it publishes an issue PR and after it pushes a review fix, CI fix, conflict resolution or saved `resume` fix. It also records them when it accepts [its own update of a branch behind `main`](#branches-behind-main), even if no repair ran. An update that idle reconciliation accepts gets its own run without agent steps or a slot. Each record contains the pushed commit and its merge base with the local `origin/main` at the time of measurement. The factory reads commits from the repository even if the run has released its slot. Git detects renames at 50% similarity and counts their edited lines under the destination path. Binary files and submodule updates contribute no lines. Records contain totals and commit IDs.

The first matching group wins. Directory and extension checks ignore case. CamelCase test suffixes use the case shown here.

1. **Test data.** All files under a directory named `testdata`, `fixtures`, `__fixtures__` or `__snapshots__` at any depth. In the test directories below, this group also includes all files except source files and the three project file types listed below.
2. **Tests.** Source files and .NET project files (`.csproj`, `.fsproj`, `.vbproj`) under `test`, `tests`, `__tests__`, `__mocks__`, `spec`, `e2e`, `cypress`, `integrationTest`, `androidTest` or a directory ending in `.Test` or `.Tests`. For source files, the name before the extension also matches if it is `test`, `tests` or `conftest`, starts with `test_` or ends in `_test`, `.test`, `.spec`, `_spec`, `Test`, `Tests` or `Spec`.
3. **Documentation.** Any file under a `doc`, `docs` or `documentation` directory at any level, or under `openspec` in the repository root. Markdown (`.md`, `.markdown`, `.mdx`), reStructuredText and AsciiDoc (`.rst`, `.adoc`, `.asciidoc`) also match. The names `README`, `LICENSE`, `COPYING`, `NOTICE`, `CHANGELOG`, `CONTRIBUTING` and `AUTHORS` match with or without `.txt`.
4. **Code.** Source extensions `.go`, `.rs`, `.py`, `.pyi`, `.rb`, `.php`, `.java`, `.kt`, `.kts`, `.scala`, `.groovy`, `.cs`, `.fs`, `.fsx`, `.vb`, `.swift`, `.m`, `.mm`, `.c`, `.h`, `.cc`, `.cpp`, `.cxx`, `.hpp`, `.js`, `.jsx`, `.mjs`, `.cjs`, `.ts`, `.tsx`, `.mts`, `.cts`, `.vue`, `.svelte`, `.astro`, `.css`, `.scss`, `.sass`, `.less`, `.html`, `.htm`, `.sql`, `.sh`, `.bash`, `.zsh`, `.fish`, `.ps1`, `.psm1`, `.lua`, `.r`, `.ex`, `.exs`, `.erl`, `.hs`, `.clj`, `.cljs` and `.dart`.
5. **Other.** All remaining paths.

Each new size includes `test_data` even when both counts are zero. Older sizes omit it. In `tasks.json`, `test_data_started_at` marks the start of continuous recording for this group. If an older factory rewrites the file without this field, recording starts again on the next upgrade.

If a factory push went unconfirmed, `resume` records the size once per run when it accepts the pushed commit as the current PR head. If the PR merges before that happens and no measurement exists, the size stays unknown.

The factory leaves the size unknown for a head pushed outside the factory. Release archive runs omit change sizes. A missing commit, Git error, five-second deadline or Git output over 1 MiB leaves the size unknown and logs a warning. Delivery continues.

Merge evidence includes `head_sha` when GitHub reports the merged PR branch head, including merges found after a restart. Older run summaries can omit either field.

### Task records

`tasks.json` covers the current UTC day and the preceding 89 days. A task belongs to the day it merged or ended without a merge. It includes all its runs, even those before the window. The file follows the dashboard's History grouping and marks each task still visible there with `listed`. It excludes release archives, active tasks and tasks waiting for a merge. A resumed task disappears until it ends again. If the factory later finds a merge, it updates the same record with the merge time and outcome.

Each record includes the issue title, PR link when available, start and end times, outcome, usage, review round count and first-round verdict when recorded. It also reports conflict repairs, CI results after Ready, escalations, command time by step and [change size](#change-sizes) for the merged head. Missing measurements stay unknown. The file omits log paths, agent output and comment bodies.

The file records the start of phase tracking in `phases_started_at`. Each task's `phases` divides elapsed time into coding, review, fix (including CI repair), conflict repair, limit pause, after Ready and other. Durations use nanoseconds. Agent work takes priority over pauses, and pauses take priority over Ready waits.

A run records provider waits in `phases.limit_pauses` with UTC endpoints. A stop ends the pause. A missing end or an older run sets `limit_pause_unknown` on the task. Unmeasured time stays in other. A restart continues a confirmed Ready wait. Finding a PR already Ready cannot confirm a start. The task sets `after_ready_unknown` when a start is missing. Both flags leave the measured portions in their phases. The optional `final_wait` splits the last wait into CI and merge time only when the same run confirms the start and records a CI pass for the merged head.

`human_waits` lists UTC intervals for merge and escalation. The `final` flag identifies intervals in the last merge wait. `unknown_waits` lists uncertain waits with their outer UTC bounds when both are known. With phase data and neither list, human wait is zero. Older task files can omit phase data entirely.

The writer rebuilds the versioned file from run records at startup and replaces it atomically when its contents change. It replaces a damaged file and leaves a newer schema untouched. A newer schema or an output larger than 16 MiB counts as a failed write.

### Daily records

The writer replaces `daily.json` atomically at startup, once a minute and at shutdown. It writes any changed `tasks.json` first, then `daily.json`, then the `state.json` heartbeat. The `tasks_written` field in `daily.json` reports whether the last task file write succeeded, including at shutdown. A missing field gives no confirmation. If either write fails, delivery and heartbeats continue. The writer retries by the next heartbeat.

In continuous mode, the writer records factory running time and slot time in nanoseconds for each UTC hour with data. Each slot is working, waiting for merge, paused for a provider or free. Release archives and released pull requests run outside slots. After a stop signal or slot quarantine, only occupied slots accrue slot time until their work ends.

Each hour groups free slot time in `free_slot_ns_by_reason`. All free slots share the first applicable reason in this table.

| Reason | When it applies |
| --- | --- |
| `paused` | A quota pause prevents the configured coder, or the coder selected by the labels of an eligible issue, from starting work. |
| `pr_limit` | Open issue PRs and reservations fill the configured PR limit. |
| `blocked_by_merge` | At least one eligible task waits only for issues whose Ready PRs this factory watches for a merge. |
| `unknown` | No discovery has finished, the last discovery failed, [repeated early failures](tool-setup.md#failed-issues) stopped dispatch, or a task needs data the factory could not read. This includes a watched blocker whose Draft status is still unknown. |
| `blocked` | An eligible task has another blocker, including an issue in another repository, a Draft or a PR this factory does not watch. |
| `no_tasks` | No eligible task remains. Tasks in progress, parent features and tasks awaiting a label, approval or retry do not qualify. |

The first two reasons follow current availability. A pause of a labeled issue and the other four reasons reflect the last discovery. Discovery uses the latest snapshot from each PR watcher, including watchers outside slots. A return to Draft takes effect at the next discovery. An hour can contain several reasons. Older records keep their `unknown` time.

The writer measures elapsed time with the monotonic clock. It splits time at UTC hour boundaries and skips gaps longer than one minute. After a clock correction, hours already recorded keep their original UTC dates. Provider pauses and recoveries still update both slot time and the hub overview, even if the clock moves back past startup.

A crash can lose time since the last write. Slot time continues across restarts, including after a change in the number of slots. `--once` and standalone `resume` add no running time or slot time. A resume accepted by a running factory uses a slot.

The file records the start of slot time separately from the start of limit use. Hours without a time record are unknown. During a temporary read failure, the writer accumulates time in memory and adds it to the saved hours when it can read the file again.

Agent usage includes all completed agent steps from the run records, including release archives and unfinished or failed tasks. It groups steps by provider, model and role on the UTC day the step finished. Legacy steps without an end time use the step's start time or the run's start time if the step has neither. The same records include usage and available limit readings from `--once` and `resume`.

Limit use is the observed increase in percentage points for each provider, model group and window. The first reading of a day sets the starting share. A fall adds nothing. A reset counts from zero only when a reading that day identified the previous window. A request spanning UTC midnight adds nothing to either day. With fewer than two readings that report a used share, that day's use is unknown.

After a backward clock correction, the first reading adds no points. It keeps the highest share seen and the stored reset time.

On startup, if the previous heartbeat is more than five minutes newer than the daily file, the writer marks the dates from that file's last write through the previous heartbeat as incomplete. After a temporary read error, the writer keeps the file and retries before the next write. It saves up to 4,096 limit readings in memory and applies them in order after the read succeeds. If the buffer fills, the writer logs a warning and marks the affected dates as incomplete.

The writer replaces a damaged file, including a file larger than 4 MiB, and rebuilds agent usage from the run records. Observations from a damaged file are lost. A file from a newer version stays untouched.

### State snapshot

`status` is `running` while the factory works, `draining` from the first shutdown signal until the workers stop, and `stopped` after an orderly stop. A reader that knows only `running` and `stopped` should treat another value as unknown. These optional fields describe the factory to local readers. A file from an older version has none of them, so treat a missing field as unknown.

| Field | Content |
|---|---|
| `draining_since` | UTC time of the first shutdown signal. Kept in the final `stopped` state. |
| `folder` | Absolute path of the checkout in which the factory runs. |
| `owner_prs` | Open PRs that a person must continue. `prs` lists them with `number`, `url`, `title`, `issue_number`, `status` (`human_review_required` or `resume_required`), `reason`, `hold_labels`, `resumable`, `approved`, `checked_at` and `evidence`. `approved` means that the review record holds a posted approval of the current head, its reviewed base is the base that GitHub reports for the PR, the PR targets `main`, and it has no hold label or known merge conflict. A record without the reviewed base does not count. `checked_at` is the time of the last completed resume check; `resumable` ends 5 minutes after it. `evidence` is a fingerprint of the PR state that the answer belongs to. `observed_at` is the time of the last successful GitHub read. `failed_at` is present while the latest read failed. An entry without `reason` has an unknown reason. See [Dashboard](dashboard.md). |
| `tool_versions` | Versions read at startup, in the order `git`, `gh`, then each distinct coder and reviewer binary. Each entry has `name` (the program as configured) and `version` (the first line of `--version`, or `unknown`). The `resume` and `archive` commands do not write it. See [Tested tool versions](tool-setup.md#tested-tool-versions). |
| `today.day` | UTC date of the summary, for example `2026-12-27`. |
| `today.runs` | Runs started that day: `total` and the counts `running`, `succeeded`, `failed`, `escalated`, `interrupted` and `other`. |
| `today.cost_usd` | Cost of that day's steps: `total`, with the number of `measured` steps out of the `eligible` ones. `total` is `null` when no step reports a cost. |
| `all_time_cost_usd` | Cost across all recorded runs, with the same `total`, `measured` and `eligible` fields as `today.cost_usd`. |

Each write selects the day again, so an idle factory publishes a summary without runs on the first heartbeat after midnight UTC. A stopped factory keeps the day of its last write. Compare `today.day` with the current UTC date before you use the values.

### Human review times

The factory records when a person reviewed a PR only for the logins in `human_review_logins` (empty by default, per repository). With an empty list it reads no reviews, and human review time stays unknown.

- **What counts.** Only a submitted review by a `User` account in the list. Pending reviews, bots, `[bot]` logins and the account `gh` is signed in as never count, even if listed. A review by another or a deleted account leaves authorship unknown.
- **Per commit.** For each PR and commit, the factory keeps the earliest submission time. A new head has no human review until someone reviews it. Review text is never read or stored.
- **Collection.** A background pass reads reviews of tracked PRs: up to 10 PRs per pass, each at most once per minute, within a budget of 30 GitHub requests per minute. A rate limit pauses the reads for one minute and doubles the pause up to one hour.
- **Coverage.** An entry in `reviews.json` records its last check and its last complete read. An incomplete page, a head change during the read, missing permissions or a rate limit marks it `partial` or `unavailable` with a reason. A change to `human_review_logins` discards the cache.

## Review records

For an interrupted automated review, the factory keeps one private checkpoint file per pull request, so `resume` can continue without repeating a completed comment, fix or push.

| Item | Value |
|---|---|
| Location | `<state>/dumb-factory/<owner>/<repo>/review-records/pr-<N>.json`, next to `factory.lock`. Directory mode `0700`, file mode `0600`. |
| Content | Repository, issue, PR, branch, expected head, round and its limit, phase (`review`, `verdict`, `fix`, `push`, `approved`), the validated verdict with reviewer provider, model and findings, the intended fix commit, the reason of an escalation, a coverage claim and the external effects of the round (key, state `pending`, `confirmed` or `absent`, comment ID). Raw agent output, transcripts, prompts, credentials and paths are never stored. |
| Bounds | 1 MiB per file, 256 records per repository, 100 findings, 20 rounds, at most one pending effect. A review that does not fit stops checkpointing instead of truncating. |

- **Writes.** Every save replaces the file atomically and must name the revision it read, so concurrent savers cannot overwrite each other. The round never decreases, the round budget never grows, and a `confirmed` effect never changes. The factory saves the intent before an external write and the confirmation after it. An effect is `absent` only with proof that the write did not happen. An ambiguous write stays `pending` until a read settles it. The factory never repeats a pending write.
- **Interim records.** An ordinary issue review (continuous and `--once`, with a reviewer) records the round start, the verdict, the fix start, the fix push, the approval with the Ready promotion, and the `automation-stopped` label of an escalation. These records carry `"interim": true`. They never authorize an automatic replay. Acting on them needs fresh GitHub evidence and a person's request.
- **Coverage.** A record with `"coverage": "intents-v1"` says that its writer saved the intent of every external write before it made it. It makes the record a candidate for reconciliation, not proof. The claim can only lapse (`"coverage": "lapsed"`), for example after a write or comment the run could not prove or a failed save. Coverage never returns. A record without the field has unknown coverage and is not a candidate.
- **Escalation.** Before the escalation comment and label, the record names the `kind`: `technical` (a failure of the factory or its tools) or `handoff` (a person decides, for example the round budget is spent or the PR changed outside the factory). An unknown reason counts as a handoff. A label effect says only that the attach call succeeded, never that the factory owns the label.
- **Comment effects.** The review comment and the escalation note end with an invisible marker (`<!-- dumb-factory:review-effect df:v1:<kind>:<sha256> -->`). After a post that reported success, one bounded read must find exactly one unedited comment of the authenticated account with exactly that body. Only then the effect is `confirmed`. A failed post or read, a missing, duplicated or edited marker, or a failed save leaves the intent `pending`, logs one warning, lapses the coverage and stops further records for the run. The review itself continues and never posts the comment again.
- **Fix and push effects.** The fix start is saved before the first coder call. After the coder succeeds, the commit to push is saved with a `pending` push effect, and the push is pinned to that commit. Only a push that reports success and that exact commit saves `confirmed`. A conflict repair pushed by the review's own conflict gate is recorded the same way (`repair:<head>:<repaired head>`). Ready and label writes follow the same pattern.
- **Lifetime.** A record survives crashes and restarts. Only a confirmed terminal outcome of the PR (Ready, merged or closed) retires it. Startup, age and telemetry cleanup never remove it. Escalated and interrupted PRs keep their record, so stale records count against the 256 limit.
- **Failing closed.** Corrupt, truncated, oversized, unknown-version, foreign-identity and symlinked files, and a records directory that was replaced after start, stop automated recovery of that PR. A save never replaces them. An older binary reports a record that keeps its schema version but has a field it does not know as corrupt, not as unknown-version. A person can inspect the file. If a record cannot be opened or written, the factory logs one warning per run, stops checkpointing that run and finishes the review unchanged.

What `resume` can do with a record, after fresh GitHub reads:

- **Fix after a review comment.** A covered `request_changes` verdict can start a local fix at its reviewed SHA when the actionable comment is proven (exact body, marker, author, unedited).
- **Hand off a suggestion-only verdict.** When a proven `request_changes` review contains only suggestions, the factory leaves the PR in Draft, posts the reason and applies `automation-stopped`. It can confirm an interrupted handoff from GitHub history. Inspect the review and decide whether any changes are needed before continuing manually.
- **Publish a stored review comment** only when the record says the comment was `absent`. It saves a pending intent, posts once, and settles the intent by an exact readback.
- **Continue after a reviewer failure.** When the round stopped with `automation-stopped` because the reviewer failed or its answer was rejected twice, `resume` runs the review again and saves its verdict together with an `absent` review comment and the original stop. An approval then goes through the hold removal to Ready. A request for changes is posted and its fix starts, if a round remains after it. In the last allowed round, a request for changes that is not suggestion-only is saved but not posted, and `resume` ends with a `rounds` refusal. If the review after a fix on this path is again such a request, `resume` saves it without posting and ends as `unsettled`. In both cases the PR stays in Draft with `automation-stopped`. The allowed rounds are the lower of the recorded and configured limits. A suggestion-only verdict is handed off as above. Before each agent turn and each write on this path, any unaccounted review, review request, Draft transition or label change in the PR timeline stops `resume`. A review, review request or Draft transition from before the stop does the same. `resume` also continues a verdict that an earlier version saved for such a stop without a comment effect: no version posted that comment, and any comment after the escalation still stops it. A stop after a conflict repair in the same round keeps its verdict local and ends as `unsettled`.
- **Publish a preserved fix.** The local branch and preservation ref must name the recorded fix, the fix must descend from the reviewed head, and origin must still report the expected old head. The host does not send an unsent fix for a proven suggestion-only request. The host sends the pinned update at most once and can confirm a pending push after a restart by exact reads of origin and GitHub.
- **Promote to Ready.** A confirmed approval can lead to Ready, after the factory proves the hold it removes (`automation-stopped`) and confirms the removal event, then the Ready transition on the same head, before it retires the record. Any unaccounted comment, edit, review, dismissal, review request, Draft transition, retarget or label change blocks promotion. A human hold always blocks it.
- **Legacy fixes.** A Draft without a record can be adopted after fresh verification of the original host review, the technical fix failure and the automatic hold (for example PR #116).
- **Preserved push requirements.** The host needs one standard GitHub HTTPS or SSH URL for each of fetch and push, Git with `hook run` and `--no-lazy-fetch`, and a private temporary directory that can execute a copy of the factory binary, because Git runs it as the pre-push hook. An existing pre-push hook, configured hook events, an old Git or a `noexec` temporary directory needs manual publication. HTTPS disables redirects for the exact transport URL.

Everything else needs a person: an inherited verdict without publication provenance, an unproven hold, an uncertain effect without readback, an ahead or divergent local branch, a head change, or any competing evidence. GitHub's label removal and Ready endpoints cannot condition on the source head, so a remote change after the last check can race a write. Reserve the PR against other local workers before you promote it.

## Stopping and resuming

The factory, `--once` and a foreground `resume` handle `SIGINT` and `SIGTERM` in two steps.

1. **First signal: drain.** The log says `shutdown requested; running agent turns finish and deliver their results`. The factory admits no new agent turn and starts no new issue, resume request, repair, retry, idle action or archive. Discovery, Ready PR observation, waits for merge or quota, outcome settlement and limit reads end at once. Running turns keep their normal time limits, such as `coder_timeout`, the 15-minute reviewer limit and the ACP limits, and deliver their results. Delivery of issue work includes its [host checks](#shutdown-and-quota-pauses), each within `check_timeout`, but no check repair. The log, the live dashboard, telemetry and the repository lock stay until the workers stop. A drain without an operational failure exits `0`, even when delivered work still needs a review.
2. **Second signal: forced stop.** The log says `second shutdown signal; stopping running agents`. The factory ends every agent with its process group, or its job on Windows, cancels host commands, runs bounded cleanup and exits `1`. If the work has already ended and only cleanup or the [wait for telemetry](#run-history-and-recovery) remains, a second signal does not change the exit code. A write that was in flight keeps its saved intent for a later readback and is never repeated. A turn that ends this way is lost. Uncommitted edits stay in the worktree and commits on the local branch. The log names them with `retained coder edits for manual recovery`.

During the drain, `state.json` has the status `draining` and the log shows `busy_slots` and each busy slot's issue or archive, provider and stage. A second factory for the same repository reports the draining one as the live owner. A `--once` run prints its final line after either step: `stopped` counts work that the shutdown ended or left for resume, and `shutdown=drained` or `shutdown=forced` says which step ended the batch. A failure before the signal still exits `1`.

After a stop, look for these log lines:

- `... run resume --pr ...` names a PR that waits for an explicit `dumb-factory resume --pr <number>`. A restart keeps the issue claimed by the open PR and does not continue it.
- `needs manual handling` names a Draft whose review record could not be saved.
- `result not delivered during shutdown` names the worktree and branch of a turn whose result was not published.

### Service managers

A service manager must send the first signal only to the factory process and wait long enough for a turn to finish. Agents run in their own process group, so a signal to the factory does not reach them. A stop that signals the whole group or kills the factory after a short timeout defeats the drain. With systemd, use:

```ini
[Service]
ExecStart=/usr/local/bin/dumb-factory
KillMode=mixed
KillSignal=SIGTERM
TimeoutStopSec=45min
```

`KillMode=mixed` sends `SIGTERM` to the factory only and kills the rest of the control group when the timeout ends. Set `TimeoutStopSec` above the longest turn limit (`coder_timeout` or the 30-minute ACP limit) plus a few minutes for delivery. With declared checks, add the number of checks times `check_timeout`, because the checks of a finished turn run during the drain. For example, three checks with the default of 600 seconds add 30 minutes. `KillMode=control-group` or a short timeout stops agents before they can deliver. `systemctl kill --signal=SIGTERM --kill-whom=main dumb-factory` sends the second signal. Other service managers need the same two settings: signal the main process only, and wait for the drain.

## Resume an interrupted review

Run `dumb-factory resume --pr 116` from a checkout whose origin matches the configured repository, with its existing configuration. A foreground resume needs a local reviewer and refuses before it starts telemetry or creates a runtime directory if none is configured. `--config` and `--debug` are accepted. The command takes one positive PR number and rejects `--once`, `--slots` and `--ui` with exit code `2`.

- **Running factory.** The client reads the PR head from GitHub and submits one local request with that expected SHA. The final line reports the PR, SHA, disposition and request ID. `accepted` exits `0` once an owner reserves the claims and a slot. Check the owner's log or its `resume_outcome` event for the result. The log line `resume review ended` has the `reason` code and, after a refusal or failure, its `detail`.
- **Free repository lock.** The foreground command uses one slot and runs only the requested continuation. It exits `0` after verified Ready, record retirement and cleanup. If cleanup fails after verified Ready, it reports `ready-cleanup-failed` and exits `1`; the review is complete and needs no retry. It skips discovery, idle and release actions, conflict repair and merge monitoring, and refreshes the offline dashboard. On quota exhaustion it exits `1` without waiting, and the checkpoint stays available.
- **Declined or unconfirmed request.** `busy`, `refused`, `unconfirmed`, operational errors and an interrupted foreground run all exit `1`. An unconfirmed request may already have reserved a worker, so check the owner's log or telemetry for the request ID before you submit again. For `busy` and `refused` the client logs `PR resume admission declined` with the `reason` code and its `detail`. An owner from an older version sends neither. The client never retries or takes over on its own. If the SHA could not be established, the command reports `unknown`.
- **Signals.** The first signal ends the reads at once. A review or fix that runs finishes and delivers its result, then the command stops, reports `disposition=stopped` and exits `1`, unless that delivery reached verified Ready. A second signal cancels the running agent (`disposition=canceled`). After verified Ready it cancels only the final read of the open PRs, and the command still exits `0`. In both cases the command cleans up its disposable worktrees, reports retained worktrees and preserved refs, and releases the lock.

**Review context.** After a successful fix push, the next reviewer gets excerpts of earlier findings with the reviewed and pushed commit IDs. During `resume`, only reviews backed by verified fix records qualify. The most recent round comes first. The factory limits each excerpt to 2 KiB of source text and the history to 8 KiB. It omits rounds that do not fit the remaining prompt budget. Reviewers still inspect the entire change.

**Recorded rounds.** A resumed run records its review rounds in the [run history](#run-history-and-recovery) like an ordinary run. The verdict appears on the [task page](dashboard.md) after the command has checked the checkout and saved the verdict. A review result that fails these checks is not recorded as the outcome of the round. A round that continues on the same head stays one round, however many times you resume it.

**Work finished during a shutdown.** Turns that were admitted before the first signal finish, and the factory delivers their results without starting the next step:

- **Draft published.** A coder that finishes after scheduling stopped still gets its PR validated, pushed and published with labels. With a reviewer it is a Draft, and the factory saves a round 1 record with `unstarted_review` and logs `run resume --pr to start its review`. Without a reviewer it is a normal PR for human review. A failed turn, refused publication, failed push or a conflict that needs a repair turn publishes nothing. The log names the worktree and branch, and uncommitted edits and commits stay there.
- **Review.** A request for changes saves its verdict, posts and confirms the comment and logs `run resume --pr to start its fix`. At the last round the usual escalation follows. An approval posts its comment and marks the PR Ready when the head and conflict checks pass. If the comment cannot be confirmed, its intent stays `pending` and the review ends before Ready, a fix or an escalation. A later `resume` reads a pending comment back instead of posting it again. A pending comment that GitHub does not show needs manual handling.
- **Fix pushed during shutdown.** The factory validates, commits and pushes the fix. When it confirms every review comment and fix push from round 1, it saves the next review and logs `run resume --pr to start the next review`. On resume it checks the published head and the earlier comments against that history before starting the reviewer. It can then publish the new verdict once and mark an approved PR Ready. Older records without this history still need manual publication.
- **Repair or archive.** A conflict or CI repair is validated and pushed as usual. With a reviewer the PR returns to Draft, no review starts, and the factory saves a round 1 record and logs `Draft PR repaired during shutdown; run resume --pr to start its review`. If the review of such a repair has already returned a result when the first signal stops the work, `resume` has no record to continue from. An approval that passes its checks still marks the PR Ready. After a request for changes or a pushed fix the factory [hands the Draft over](#failed-github-actions-checks) with a comment and `automation-stopped`. A repair or CI turn that was not admitted returns no PR to Draft and starts no CI rerun. An archive turn publishes its archive PR and skips the merge wait. The Milestone stays open, and the next start monitors that PR and creates no other.

### Resume admission mailbox

A running continuous factory accepts local resume requests through `resume-mailbox/` next to `factory.lock`. `--once` and foreground resume skip the mailbox.

- The owner publishes a fresh generation in `owner.json` while it holds the lock and scans once per second, independently of discovery, idle reconciliation and quota waits. A client submits once after lock contention. The request binds a random ID, the repository, PR, full observed SHA and a 30-second deadline to that generation.
- The scheduler returns busy for occupied capacity, an in-flight request or worker for the same PR, an active worker for the linked issue, idle reconciliation or a coder quota pause. It reserves the issue, PR and one slot together before it acknowledges. After Ready, the owner keeps the claims during monitoring. In bounded mode an accepted handoff frees the slot after cleanup. After a start, the mailbox opens when the factory has found its [open Ready PRs](#ready-prs-and-slots).
- For a busy or refused request the owner logs `resume admission ended` with the `reason` code and `detail`. It also writes them to `reply-reason-<id>.json` before the reply, and shortens a long detail to fit. The reply itself keeps its fields, so clients and owners of different versions work together. Without a usable reason file the client reports only the disposition.
- An accepted worker runs even if the acknowledgement write fails. The telemetry writer records `resume_accepted` and `resume_outcome` in the run's `events.jsonl`, with request ID, PR, head, step, round and a reason code.
- A lost, invalid or late reply, or a canceled wait, leaves admission `unconfirmed`. The published request stays eligible until its deadline. The owner consumes each request at most once and never replays requests after a restart. After a crash of the owner, a client can wait up to 30 seconds and report `unconfirmed`.
- Files are versioned JSON of at most 1 KiB, published by atomic rename. Symbolic links, changed paths and unexpected fields are rejected. The mailbox assumes a private local state directory used only by the same user. Expired files are removed one minute after their deadline, or by their age when the name holds no deadline.

## Agents of running factories

`dumb-factory agents` lists the running continuous factories of this state directory with the provider, model, effort, binary and transport of the coder and the reviewer. It works from any directory, reads no configuration and contacts no factory.

```text
$ dumb-factory agents
acme/api
  Coder     codex · CLI default · CLI default · binary codex · transport headless
  Reviewer  Disabled
acme/web
  Coder     claude · opus · high · binary claude · transport headless
  Reviewer  antigravity · CLI default · CLI default · binary agy · transport acp
```

- `--repo <owner/repo>` limits the list to one factory. If it does not run, the command exits with code `1`. `--config` and the other factory flags are refused with code `2`.
- A factory that is stopping, runs with `--once` or runs a foreground `resume` is not listed. Files that a crashed factory left behind are ignored.
- The factory publishes its settings in `control-mailbox/owner.json` and holds a lock on `control-mailbox/owner.lock` while it accepts requests. `agents` tests only this second lock, so it never competes for `factory.lock`. Paths, permissions and JSON follow the same rules as the [resume mailbox](#resume-admission-mailbox), with at most 64 KiB per file.

### Change the agents

`dumb-factory switch` changes the coder or the reviewer of a running continuous factory without a restart. `dumb-factory reload` reads the startup file again and applies both roles. Changes live in memory. The commands write no file, and a restart returns to the startup file.

```text
$ dumb-factory switch coder --repo acme/web --provider codex --model <model> --effort high
acme/web: applied
$ dumb-factory switch coder --repo acme/web --reset
acme/web: applied
$ dumb-factory reload --repo acme/web
acme/web: applied; changed settings that need a restart: slots
```

- `switch` takes one role, `coder` or `reviewer`. The other role stays as it is.
- `--provider`, `--binary`, `--transport`, `--model` and `--effort` name the new values. A field that the command does not name stays as it is. A new provider first sets the other four fields to its defaults.
- `--reset` restores one role from the accepted file settings. These are the settings of the startup file at the start or at the last successful `reload`. It cannot be combined with new values.
- `--repo <owner/repo>` selects the factory. Without it the command uses the GitHub origin of the current checkout. `--config` is refused with code `2`.
- A binary must be the default program of the provider or named for it in the accepted file settings. A path must be absolute.
- The reply is `applied` or `unchanged` with exit code `0`. A refused request, a factory that does not run and an unconfirmed result exit with code `1`. After `unconfirmed`, compare `dumb-factory agents` before you repeat the command.
- `agents` marks a role that differs from the accepted file settings with `(temporary)`. The dashboard still shows the settings of the start.

`reload` always reads the file that the factory started with. It checks the whole file and changes both roles together. A success also ends temporary changes. Nothing changes if the file is missing or invalid, names another repository, or enables or disables the reviewer. Other changed settings take effect after a restart, and the reply names them.

### When a change takes effect

Each new attempt uses the current settings of its role, also in a resume that the running factory accepted. An attempt that already runs keeps its settings. Commits, PR labels, comments and history name the agent that did the work. An idle ACP coder session closes when the coder settings change, also if they change back before the next step. The next step then starts a fresh session. A change of only the reviewer does not close it.

- **Coder.** The settings apply to new issues, review fixes, check, CI and conflict repairs, and Milestone archives. CI and conflict repairs and archives always run headless.
- **Labelled issues.** An issue whose [coder labels](tool-setup.md#coder-settings-per-issue) selected a pair keeps the coder of its start until its work ends.
- **Quota wait.** Work that waits for a [provider quota](tool-setup.md#provider-quota-pauses) continues when its role moves to another provider. The factory first repeats the checks of the interrupted step. The review round and the repair budgets stay the same. New issues start again if the new coder provider is available. The former provider stays paused. A change that keeps the paused provider waits for its deadline.

### Interrupted work

A quota can stop a coder after it changed files. What happens next depends on the transport of the stopped coder and of the current one:

| Stopped coder | Current coder | Result |
|---|---|---|
| headless | headless | The current coder continues with the verified edits. |
| headless, in an implementation | ACP | No coder starts once the headless coder ran and created its branch. |
| headless, in a fix or repair | ACP | The current coder continues only in a clean checkout at the expected commit. |
| ACP | any | Uncommitted edits stay for inspection, and no coder starts. A clean checkout at the expected commit continues with a fresh session. |

Before each continuation the factory compares the checkout with the branch and commit of the step. A step that waited before its first call, including an archive, needs a clean checkout at that commit. No coder starts if the branch or commit changed or if a Git operation such as a merge is unfinished. An unfinished operation also stops the host commit after a coder run. A headless check repair also needs a clean checkout before it continues. If the settings change again before the coder of a review fix starts, the next coder receives the edits as they are at that moment.

An implementation with a headless coder makes this comparison before it waits for the provider of the current coder, and again after the wait.

A process that a headless coder started can still run after the coder reports a quota. That process could change files later. No coder continues in that checkout, even if the settings did not change or the factory is stopping.

A CI repair keeps its attempt and its edits during a quota pause. Before the current coder continues, the factory checks the checkout and then the PR. While GitHub has not reported whether the PR can merge, the factory waits and repeats only the PR checks: its state, head, labels, issue and approval. The factory checks the failed run only after GitHub reports that the PR can merge, so a successful rerun does not end the wait earlier. After these checks pass, the factory checks the checkout again, and the current coder receives the edits as they are at that moment. If the repair is no longer needed or the PR has a merge conflict, the factory ends the repair and gives the attempt back.

A check repair of a CI fix repeats the PR checks and checks the failed run in the same way. It checks the checkout after GitHub confirms the PR and the failed run, and continues only without uncommitted edits. If the CI repair is no longer needed or the PR has a merge conflict, the factory gives the attempt back, and the fix stays local and is not pushed.

A CI repair of an issue PR, its first start included, also needs a PR that still claims the issue.

After the PR exists, a check repair, a review fix or a conflict repair continues only if the PR keeps its head, issue and approval and no label holds it. If the factory recorded the review comment that requested a fix, that comment must also still exist unchanged. After an ACP or App Server review, `main` must also still be at the commit that the review is bound to, in the checkout and on GitHub. The base that a headless Claude or Codex review records does not add this rule. These two rules also apply to a check repair of that fix. If GitHub cannot be read, the factory repeats all these checks until they succeed or refuse.

When no coder starts, the log line `the coder did not start` gives the worktree path and the reason. The worktree, its edits, branch and commits stay unchanged, also after the factory stops. The attempt uses no review round or repair. An issue without a PR is not started again until the factory restarts. A Draft gets a comment with the reason and the label `automation-stopped`. A later change of settings does not continue this work. Inspect the worktree and keep what you need before you remove it.

## Archive a completed Feature

`dumb-factory archive --feature <number>` archives the OpenSpec changes of one completed Feature that has no release Milestone. It runs in the foreground, opens at most one archive PR and leaves the merge to the owner. Release Milestones keep their own [archive workflow](architecture.md#feature--milestone-lifecycle-automation).

```sh
dumb-factory archive --feature 614 --change add-thing --change fix-thing
```

| Flag | Meaning |
|---|---|
| `--feature <number>` | Required, once. A decimal number from 1 to 2147483647. |
| `--change <name>` | An active OpenSpec change to archive. Repeat the flag with a different name for each change. |
| `--config <path>`, `--debug` | As for the factory. |

The command rejects positional arguments, unknown flags, a repeated `--feature`, the same `--change` name twice, an invalid change name, and `--once`, `--slots` or `--ui` with exit code `2`.

**Prerequisites.** Run the command from a checkout whose origin matches the configured repository, with an existing configuration. Stop a running factory for that repository first: the command takes the [repository lock](#repository-ownership), and on contention it exits `1` before it reads GitHub or launches a coder. The authenticated `gh` user needs write, maintain or admin permission. The coder uses `archive_skill` (default `.agents/skills/archive-milestone/SKILL.md`). The lifecycle settings `auto_close_features`, `auto_close_milestone` and `auto_archive_openspec` do not matter.

**Eligibility.** The command reads fresh GitHub evidence and refuses the request before it launches a coder unless all of the following hold:

- The issue has the `type:feature` label, is closed as completed and has no Milestone.
- It has at least one child, and every child is closed. Children are native sub-issues, `- [ ] #N` and `- [x] #N` task lines in the Feature body, and issues whose body says `Part of #<Feature>`.
- The Feature body references at least one `openspec/changes/<name>` path.
- No open `release/*` Milestone references a selected change in its description or in one of its Features.

The command resolves the referenced changes at the fetched `origin/main` commit. In a public or internal repository, pass one `--change` for each active change. A missing or different set exits `1`, names the resolved changes and launches nothing. In a private repository `--change` is optional; when given, it must match too. The log names the selected changes before the coder starts.

**Publication.** The coder receives the Feature number, the branch `spec/archive-feature-<N>`, the date and the change list, but no Feature title or body. The host commits the reported edits and refuses a commit that changes any path other than the selected change directories, their `openspec/changes/archive/<date>-<name>/` destinations and the main specs named in their delta specs. It pushes the branch and opens a PR against `main` without a Milestone or Draft stage, with the usual coder labels. Before the push it saves the request in `feature-archives/feature-archive-<N>.json` next to `factory.lock`. A merge conflict with `main` is reported, not repaired. A running factory does not repair or escalate `spec/archive-feature-*` PRs either. On quota exhaustion the command stops and exits `1`.

The command performs no Milestone, Feature closure or release action.

**Run history.** After it takes the lock, the command starts the [telemetry writer](#run-history-and-recovery). It opens no dashboard port. Each attempt to launch the coder, publish a recorded head or reuse the open archive PR is one `archive` run with `feature_number`, the branch, the selected changes, the coder usage and the PR URL. All attempts for one Feature share a task cycle until its archive PR merges or closes. A published or reused PR leaves the cycle waiting for merge. A running factory later records the merge or closure from the PR state.

- With `compare_archive_plans`, a new archive commit also stores an [`archive_comparison`](#recorded-outcome) with `feature_number`. The lifecycle settings do not matter here.
- `no work`, a handoff, a refused request and lock contention record no run.
- A coder failure ends the run as `failed`, a merge conflict as `escalated` and a stop as `interrupted`. The command closes the writer before it releases the lock.
- If the history cannot be opened, the command logs `telemetry disabled` and archives without history. The result and exit code stay the same.

**Outcomes.** The last log line names the `result`, the selected `changes` and the `pr_url` when one exists.

| Result | Meaning | Exit code |
|---|---|---|
| `publish` | A new archive PR was published, or a recorded pushed head got its PR. | `0` |
| `reuse` | The open archive PR matches the saved request, branch and head. No coder runs, and nothing is pushed or written to GitHub. `--change` is not needed. | `0` |
| `no work` | All referenced changes are absent from `main`, or the recorded archive PR merged and removed them. | `0` |
| `handoff` | A maintainer must decide. No coder runs and nothing is published. | `1` |

Other refusals and failures also exit `1`. A **handoff** happens, with the PR URL when one exists, when:

- an open archive PR has no saved request, or the Feature evidence or the PR head changed since publication;
- several archive PRs are open, or the branch head differs from the PR head;
- the recorded PR no longer targets `main`;
- the prior archive PR closed without merging, or it merged but left selected changes active;
- `spec/archive-feature-<N>` exists without a matching saved request.

The command never replaces a closed archive PR.

## Record a session outside factories

`dumb-factory session record` stores the token usage and reported cost of the current Claude Code or Codex session. The hub shows the records in [Sessions outside factories](statistics.md#sessions-outside-factories). Run the command from inside the session, for example as a shell command of the agent. With `--cwd` it records the sessions that started in a folder instead. The [session skill](tool-setup.md#session-skill) tells an agent how to run it, and the setup guide lists the [sandbox permissions](tool-setup.md#sandbox-permissions) it needs.

```sh
dumb-factory session record --provider claude --category planning
dumb-factory session record --provider codex --category coding
dumb-factory session record --provider codex --category coding --cwd ../worktrees/author --task https://github.com/acme/api/pull/7
dumb-factory session record --provider claude --category orchestration --task https://github.com/acme/api/pull/7 --task https://github.com/acme/api/pull/9
```

| Flag | Meaning |
|---|---|
| `--provider <claude\|codex>` | Required. The harness of the sessions. |
| `--category <name>` | One of `planning`, `orchestration`, `coding`, `review`, `operations` and `other`. Required for the first recording of a session and for every call with `--cwd`. A repeat of the current session without it keeps the stored category. |
| `--cwd <folder>` | Records every root session of the provider that started in this folder, each in its own record with the given category. See [Sessions in a folder](#sessions-in-a-folder). |
| `--task <text>` | Optional and repeatable. Links the session to a task, such as the URL of a pull request or the name of a release. See [Task labels](#task-labels). |

- **Selection.** Without `--cwd`, the command reads the session ID only from the variable of the named provider: `CLAUDE_CODE_SESSION_ID` for `claude` and `CODEX_THREAD_ID` for `codex`. The variable of the other provider does not matter. A Codex session that Claude Code started therefore records only itself with `--provider codex`. There is no flag for the ID. Other sessions of the repository are neither counted nor offered. The [setup guide](tool-setup.md#session-variables) lists the verified harness versions.
- **Logs.** It opens the logs only for reading. Claude Code logs are under `CLAUDE_CONFIG_DIR`, or `~/.claude` when the variable is unset. Codex logs are in `sessions` and `archived_sessions` under `CODEX_HOME`, or `~/.codex` when the variable is unset. Subagent usage counts in the root session. A run in a subagent updates the record of its root. Codex reports no cost, so the cost of a Codex record is unknown. A compressed Codex log that may belong to the session cannot be read and marks the record partial.
- **Factory work.** It refuses a session whose working folder is inside the [runtime directory](#runtime-directory-and-worktrees) of a factory, because the factory already counts it.
- **Record.** It writes `dumb-factory/.sessions/<provider>-<root session ID>.json` in the [state directory](#repository-ownership) and replaces it on each repeat. The record holds the category, the task labels, the `owner/repo` of the GitHub origin if the working folder still exists, and usage by UTC day and model. A repeat after the folder was removed keeps the stored repository. It holds no prompt, answer, file name or path. A repeat that reads less usage than the record keeps the earlier usage, marks the record partial and prints a warning.
- **No remote calls.** The command runs only `git remote get-url` in the working folder. It contacts no service and starts no model.

| Exit code | Meaning |
|---|---|
| `0` | The record was stored. The output names the root session, its category and its task labels, and says if the usage is incomplete. |
| `1` | Nothing was stored. Without `--cwd`, the session variable of the provider is unset or not a valid ID, no log or a log of another session matches, the parent chain is incomplete, the session belongs to a factory, the logs hold no readable usage, another command records the same session, or the state directory cannot be written. The error names the directory. An earlier record stays unchanged. |
| `2` | Invalid arguments: a missing or unknown provider, an unknown category, an empty folder, `--cwd` without `--category`, an empty `--task` next to other labels, a label that is not valid UTF-8, a positional argument, an unknown flag or a factory flag such as `--config` before `session`. A first recording without `--category` also exits with code `2`. Nothing is stored. |

### Sessions in a folder

With `--cwd <folder>` the command needs no session variable, so it also runs in a normal terminal. An orchestrator uses it for the worktree of a thread it started, after the thread has finished.

- **Match.** A session matches if the first working folder in its log equals the folder after links are resolved. A later change of folder does not count, and subfolders do not match. A relative folder starts at the current folder. A folder that no longer exists is compared by its path. Subagents count in their root session, and a subagent whose root started elsewhere is not recorded.
- **Scope.** The call takes every matching root session, whatever its age or purpose. Use it only for a folder made for one task, never for the shared checkout of a project. Record separate author and reviewer worktrees in separate calls. A later fix thread in the author's worktree is recorded with the author.
- **Factory folders.** It refuses a folder inside the [runtime directory](#runtime-directory-and-worktrees) of a factory before it reads a log.
- **Records.** Each root session gets its own record, lock and marks, and the same rules as a single recording apply. A repeated call updates every record and applies the new category.
- **Compressed Codex logs.** The folder of a session whose only log is compressed is unknown. If such logs or unreadable log folders exist, the command warns that sessions can be missing.
- **Output.** The command prints one block per recorded session and then `recorded <n> of <total> <harness> sessions`. Each failed session is named with its error on standard error.

| Exit code | Meaning |
|---|---|
| `0` | Every matching session was recorded. |
| `1` | No session of the provider started in the folder, the folder is inside a factory runtime directory or cannot be inspected, or at least one session failed. The other sessions are still recorded, and the output says how many failed. A failed session keeps its earlier record. |

### Task labels

`--task <text>` stores a label of the caller's choice. The command does not check it and contacts no service for it. The text is stored as given, including spaces and line breaks. The output prints each label quoted on its own `task:` line.

- **Several tasks.** Repeat the flag when one session serves several tasks, such as an orchestrator of two pull requests. The record holds each label once, in a fixed order, so the order of the flags does not matter. The usage is not divided between the tasks.
- **Replace.** A call with `--task` replaces all stored labels. An orchestrator that records itself again must pass the labels of all its pull requests so far.
- **Keep.** A call without `--task` keeps the stored labels.
- **Clear.** A single empty label, `--task ""`, removes all labels. An empty label next to other labels exits with code `2`.
- **Folders.** With `--cwd`, the labels of the call apply to every recorded session. Without `--task`, each session keeps its own labels, even when the category changes.

## Dashboard and hub

The factory renders the dashboard and, with `--ui`, serves it. See [Dashboard](dashboard.md) for the views, metrics and API, and [Overview of all factories](hub.md) for `dumb-factory hub`.
