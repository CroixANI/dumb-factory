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

## Bounded Ready handoff

For a continuous trial, set `"slots": 2` and `"max_open_issue_prs": 3` in the existing configuration, then start the factory without `--once`. After a verified Ready handoff and successful worktree cleanup, the PR appears under **Waiting PRs** and its former slot can take another issue. A confirmed conflict or failed Actions check can bring the PR back into a worker slot for repair. The operator still decides when to merge.

When the log reports `open issue PR limit reached`, compare `prs` and `reservations` with `limit`. Manual and Draft PRs linked to issues count too. Compare time waiting for a slot, Ready-to-merge time and repair activity with the default run. See [trial measures](ready-pr-slot-analysis.md#what-to-measure-in-a-trial).

To roll back, stop normally with Ctrl+C, remove `max_open_issue_prs` or set it to zero, and restart. Open PRs continue to claim their issues. New workers wait inline for merge or closure.

## Runtime directory and worktrees

Each process creates its own runtime directory under the OS user cache directory. If Go cannot resolve that directory, the process uses the OS temporary directory instead. By default, the factory creates its worktrees here, outside the primary checkout. Git stores their metadata in the repository's `.git` directory. `log_dir` and `--config` can point to any local path, including a path inside a repository.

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
- With [host-managed commits](tool-setup.md#host-managed-commits), cleanup retains dirty or unverifiable edit worktrees. The log names the path. Inspect `git status` and the diff, and save untracked files too, before you recover files. A retry can move the previous checkout into a `retained-*` directory beside the run directory, and an unfinished archive is preserved on a `work/retained-*` branch. A restart does not import these files. Retained worktrees use disk until you remove them with `git worktree remove <path>`, only on a clean, inactive checkout. A busy checkout, an unrelated local commit or a remote branch with an uncertain publication needs manual reconciliation: compare local and remote heads and check for an existing PR before you retry. `hold_failed_issues` avoids repeated failed attempts.
- On exit, the process removes its own runtime directory except for retained worktrees and their parents. It never removes the directory of another process.
- At startup in continuous and `--once` modes, the factory runs `git worktree prune`. This clears stale worktree metadata. It does not delete runtime directories.
- A hard kill (`SIGKILL` or power loss) can leave a runtime directory behind. A later start does not delete it. Delete it by hand when no `dumb-factory` process uses it.

For worktree details, see [Runtime Directory & Worktrees](./architecture.md#runtime-directory--worktrees).

### MCP review attempt lifecycle

The Antigravity ACP review adapter uses ACP for the assignment and turn status and MCP for one typed verdict. Headless review is the default. See [reviewer setup](tool-setup.md#opt-in-antigravity-acp-review) and [coder turns](agent-runtime.md#acp-coder-turns).

1. The host creates a private `attempt-<random-id>/` directory under its runtime directory, outside the checkout. Its `attempt.json` binds the repository, issue, run, role, attempt ID, review round and the base and head SHAs. The host registers its own executable as an MCP server for this session only.
2. The harness launches `dumb-factory mcp --issue <N>` as a child. The child bypasses factory setup, repository locking and GitHub access, and opens no listener. It speaks JSON-RPC over stdio, one UTF-8 line per frame (at most 1 MiB). It supports MCP revisions 2025-11-25 and 2026-07-28.
3. A reviewer can call only `submit_review` (verdict, summary and comments with file, line, severity and text). Only a child that is assigned the coder role exposes `submit_result`. Invalid arguments leave the attempt open. The child writes the validated record to `result.json` atomically, and a duplicate or competing call cannot replace it.
4. After ACP reports `end_turn` and the child exits cleanly, the host validates the record again (owner, size, identity, schema), removes the attempt files and only then releases the verdict to the usual head and revision checks.

On cancellation, timeout, permission denial or failed turn, the host stops the children and cleans up the attempt. A missing, malformed or stale record, an unsafe path or a cleanup error blocks publication. Console output cannot supply a missing verdict. If the adapter cannot call its tool unattended, the attempt fails without switching transports or replaying the turn. Confirmed quota exhaustion takes precedence over a missing record. Recovery uses a fresh attempt ID for the same logical round. A restart never adopts a leftover result.

### ACP review recovery and rollback

- **Technical stop.** A permission denial, timeout, missing submission, dirty checkout or revision drift invalidates the attempt. An approval with skipped or truncated evidence fails with `incomplete ACP inspection`. The eligible PR stays in Draft, and the factory can post the reason and apply `automation-stopped`. Inspect the round, attempt and failure phase in run history. See the [qualification results](agy-acp-native-review.md).
- **Resume.** After you address the cause, run `dumb-factory resume --pr <number>` for an eligible Draft. See [Resume an interrupted review](#resume-an-interrupted-review). A confirmed quota pause in continuous operation keeps the logical round for a fresh attempt. Foreground resume and `--once` stop without waiting. Leave human holds and ambiguous effects for manual handling.
- **Roll back.** Set `reviewer.transport` to `headless` or remove the field. Restart the factory with that configuration, or use it for foreground resume while the repository lock is free. The factory never replays a paid ACP turn on another transport. Headless Antigravity needs the complete prompt to fit within 1 MiB. If it does not, keep the Draft for human review.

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

## Failed GitHub Actions checks

While it waits for a Ready factory PR to merge, the host checks completed `pull_request` workflows for the same repository, branch, PR and head. Idle reconciliation can also pick up an attributed Ready PR after a restart. A pending run, an unrelated workflow, missing approval or a human hold does not start a fix. External checks and push-only workflows are outside this loop.

- **Failed steps.** The coder receives the job and step names and up to 8 KiB of failed log output as untrusted evidence. Keep secrets out of CI output. The host verifies the checkout and PR again before it pushes. With review enabled, an issue PR returns to Draft before the push and passes internal review again.
- **Infrastructure failures** without a failed step: the host can rerun failed jobs. A billing restriction, or a job that never started and whose annotations cannot be read, needs the operator. The factory never changes billing settings. `gh` needs Actions read access for diagnosis and write access for reruns.
- **Budget.** Three attempts per PR across pushes and restarts. A coder invocation or a workflow rerun uses one. Review and merge-conflict budgets are separate.

On exhaustion or unsafe recovery, the factory records a handoff in `ci/pr-<number>.json` next to the repository lock, logs `CI recovery needs managing session`, and tries to comment and apply `automation-stopped` after it rechecks ownership. The record holds the PR, head, run ID, workflow attempt, recovery count and reason, and no CI logs. Removing the label does not reset the local budget. Resolve the cause before you clear the hold.

## Milestone completion retries

With `auto_close_milestone` enabled, a failed attempt to complete a release Milestone leaves it open and delays the next attempt. Failures include a failed archive coder or PR publication, an archive PR closed without merge, OpenSpec changes that remain after the archive, a failed refresh and a failed closure.

- The first failure delays the next attempt by `poll_interval`. Each further failure doubles the delay, up to one hour. A `poll_interval` above one hour is used unchanged. Each Milestone has its own count. The warning log shows `consecutive_failures` and `cooldown_until`.
- The count resets when the factory closes the Milestone, or when it is closed by hand, renamed away from `release/` or deleted. A reopened Milestone is tried at once. A failed listing, a canceled attempt, a quota pause and an ineligible Milestone change nothing.
- After 5 consecutive failures the release shows as escalated in the [dashboard](#dashboard). Retries continue.
- The count is kept in memory. To retry at once after you fix the cause, restart the factory.

## Run history and recovery

After it takes the lock and before the first dispatch, the factory starts one telemetry writer for the repository. Every worker slot, review round, fix, conflict repair, merge wait and archive sends updates to it. The writer stores them next to `factory.lock`, under `<owner>/<repo>/` of the state directory. Directories use mode `0700` and files use mode `0600`.

| File | Content |
|---|---|
| `runs/<run-id>/run.json` | Versioned summary of one run: issue or archive identity, milestone, slot, branch, PR, stage, status, timestamps and steps. |
| `runs/<run-id>/events.jsonl` | Timestamped stage, progress and step events of that run. |
| `provider-events.jsonl` | Sanitized provider quota transitions (`paused`, `deadline_extended`, `probe`, `recovered`) with the affected slots. |
| `state.json` | Heartbeat snapshot of the process, its status, folder, slots, waiting PRs and current UTC day. Refreshed every 10 seconds, also while idle or draining. See [State snapshot](#state-snapshot). |
| `reviews.json` | Cached human review times per PR and commit. See [Human review times](#human-review-times). |
| `releases.json` | Cached GitHub Releases, `release.yml` publication attempts and release milestones, with coverage per source. |
| `limits.json` | Last reading of the provider limit windows with its observation time. |
| `dashboard.html` | Offline dashboard. See [Dashboard](#dashboard). |
| `review-records/`, `ci/`, `resume-mailbox/` | Review checkpoints, CI recovery handoffs and the resume mailbox. See [Review records](#review-records), [Failed GitHub Actions checks](#failed-github-actions-checks) and [Resume admission mailbox](#resume-admission-mailbox). |

- **One run per attempt.** Each attempt on an issue has its own run ID, including a retry and a reused slot. A run moves through the stages `preparing_worktree`, `coding`, `publishing_pr`, `reviewing`, `fixing`, `waiting_merge` and `archiving`, and ends in stage `completed`, `escalated` or `failed`. The `status` is separate: `running`, `succeeded`, `failed`, `escalated` or `interrupted`. A run in stage `completed` has status `succeeded`. A run that a shutdown stopped, or that the next start found unfinished, has status `interrupted` and keeps its last stage. The failure cause tells them apart: `shutdown` or `interruption`.
- **Slot assignments.** A run summary keeps its original `slot`. The optional `slot_transitions` array records a timestamp and a `slot`. Zero releases the slot for background waiting. A positive number assigns a slot for repair.
- **Steps carry identifiers.** Every harness invocation is a step with `blueprint_id` (`builtin-issue` or `builtin-archive`), `stage_id` (`implementation`, `review`, `fix`, `conflict-repair`, `archive` or `merge-wait`), `worker_id` (`coder`, `reviewer` or `host`), a one-based `attempt` and the review `round`. Waiting for the merge is a `host` step.
- **Quota pauses** never end a run. The first invocation after a pause is a new attempt of the same stage and round. The wait is stored as `wait_ms`, separate from `duration_ms`.
- **Unknown is not zero.** Tokens, cost and turns that a provider does not report stay unknown. Aggregates show how many invocations were measured out of those eligible.
- **Recovery after a crash.** At startup the factory reads the stored summaries once. Unfinished runs get status `interrupted` and are not shown as active slots. An incomplete final event line is ignored, and an unreadable summary is skipped with a warning. Earlier provider pauses stay as history, but a restarted factory probes the provider itself.
- **Telemetry never blocks work.** The writer uses a bounded queue. If storage fails or the queue fills, the factory logs a warning (once per failure streak) and keeps processing issues. If telemetry cannot start, it logs `telemetry disabled` and runs without history. A run's final summary has its own reserve. If that reserve is full, the factory logs `terminal reserve full`, and the run can stay `running` until the next start marks it `interrupted`.
- **Shutdown.** The workers stop first. Then the writer stores every accepted update and publishes a final `stopped` snapshot. Only after that, the factory removes the runtime directory and releases the lock. The wait for the writer is bounded (10 seconds). If storage is stuck, the factory logs `telemetry did not drain before shutdown` and continues. A process that stays alive keeps the lock until the writer finishes.

### State snapshot

`status` is `running` while the factory works, `draining` from the first shutdown signal until the workers stop, and `stopped` after an orderly stop. A reader that knows only `running` and `stopped` should treat another value as unknown. These optional fields describe the factory to local readers. A file from an older version has none of them, so treat a missing field as unknown.

| Field | Content |
|---|---|
| `draining_since` | UTC time of the first shutdown signal. Kept in the final `stopped` state. |
| `folder` | Absolute path of the checkout in which the factory runs. |
| `today.day` | UTC date of the summary, for example `2026-12-27`. |
| `today.runs` | Runs started that day: `total` and the counts `running`, `succeeded`, `failed`, `escalated`, `interrupted` and `other`. |
| `today.cost_usd` | Cost of that day's steps: `total`, with the number of `measured` steps out of the `eligible` ones. `total` is `null` when no step reports a cost. |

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
- **Failing closed.** Corrupt, truncated, oversized, unknown-version, foreign-identity and symlinked files, and a records directory that was replaced after start, stop automated recovery of that PR. A save never replaces them. A person can inspect the file. If a record cannot be opened or written, the factory logs one warning per run, stops checkpointing that run and finishes the review unchanged.

What `resume` can do with a record, after fresh GitHub reads:

- **Fix after a review comment.** A covered `request_changes` verdict can start a local fix at its reviewed SHA when the actionable comment is proven (exact body, marker, author, unedited).
- **Publish a stored review comment** only when the record says the comment was `absent`. It saves a pending intent, posts once, and settles the intent by an exact readback.
- **Publish a preserved fix.** The local branch and preservation ref must name the recorded fix, the fix must descend from the reviewed head, and origin must still report the expected old head. The host sends the pinned update at most once and can confirm a pending push after a restart by exact reads of origin and GitHub.
- **Promote to Ready.** A confirmed approval can lead to Ready, after the factory proves the hold it removes (`automation-stopped`) and confirms the removal event, then the Ready transition on the same head, before it retires the record. Any unaccounted comment, edit, review, dismissal, review request, Draft transition, retarget or label change blocks promotion. A human hold always blocks it.
- **Legacy fixes.** A Draft without a record can be adopted after fresh verification of the original host review, the technical fix failure and the automatic hold (for example PR #116).
- **Preserved push requirements.** The host needs one standard GitHub HTTPS or SSH URL for each of fetch and push, Git with `hook run` and `--no-lazy-fetch`, and a private temporary directory that can execute a copy of the factory binary, because Git runs it as the pre-push hook. An existing pre-push hook, configured hook events, an old Git or a `noexec` temporary directory needs manual publication. HTTPS disables redirects for the exact transport URL.

Everything else needs a person: an inherited verdict without publication provenance, an unproven hold, an uncertain effect without readback, an ahead or divergent local branch, a head change, or any competing evidence. GitHub's label removal and Ready endpoints cannot condition on the source head, so a remote change after the last check can race a write. Reserve the PR against other local workers before you promote it.

## Stopping and resuming

The factory, `--once` and a foreground `resume` handle `SIGINT` and `SIGTERM` in two steps.

1. **First signal: drain.** The log says `shutdown requested; running agent turns finish and deliver their results`. The factory admits no new agent turn and starts no new issue, resume request, repair, retry, idle action or archive. Discovery, Ready PR observation, waits for merge or quota, outcome settlement and limit reads end at once. Running turns keep their normal time limits, such as `coder_timeout`, the 15-minute reviewer limit and the ACP limits, and deliver their results. The log, the live dashboard, telemetry and the repository lock stay until the workers stop. A drain without an operational failure exits `0`, even when delivered work still needs a review.
2. **Second signal: forced stop.** The log says `second shutdown signal; stopping running agents`. The factory ends every agent with its process group, or its job on Windows, cancels host commands, runs bounded cleanup and exits `1`. A write that was in flight keeps its saved intent for a later readback and is never repeated. A turn that ends this way is lost. Uncommitted edits stay in the worktree and commits on the local branch. The log names them with `retained coder edits for manual recovery`.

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

`KillMode=mixed` sends `SIGTERM` to the factory only and kills the rest of the control group when the timeout ends. Set `TimeoutStopSec` above the longest turn limit (`coder_timeout` or the 30-minute ACP limit) plus a few minutes for delivery. `KillMode=control-group` or a short timeout stops agents before they can deliver. `systemctl kill --signal=SIGTERM --kill-whom=main dumb-factory` sends the second signal. Other service managers need the same two settings: signal the main process only, and wait for the drain.

## Resume an interrupted review

Run `dumb-factory resume --pr 116` from a checkout whose origin matches the configured repository, with its existing configuration. A foreground resume needs a local reviewer and refuses before it starts telemetry or creates a runtime directory if none is configured. `--config` and `--debug` are accepted. The command takes one positive PR number and rejects `--once`, `--slots` and `--ui` with exit code `2`.

- **Running factory.** The client reads the PR head from GitHub and submits one local request with that expected SHA. The final line reports the PR, SHA, disposition and request ID. `accepted` exits `0` once an owner reserves the claims and a slot. Check the owner's log or its `resume_outcome` event for the result.
- **Free repository lock.** The foreground command uses one slot and runs only the requested continuation. It exits `0` after verified Ready, record retirement and cleanup. If cleanup fails after verified Ready, it reports `ready-cleanup-failed` and exits `1`; the review is complete and needs no retry. It skips discovery, idle and release actions, conflict repair and merge monitoring, and refreshes the offline dashboard. On quota exhaustion it exits `1` without waiting, and the checkpoint stays available.
- **Declined or unconfirmed request.** `busy`, `refused`, `unconfirmed`, operational errors and an interrupted foreground run all exit `1`. An unconfirmed request may already have reserved a worker, so check the owner's log or telemetry for the request ID before you submit again. The client never retries or takes over on its own. If the SHA could not be established, the command reports `unknown`.
- **Signals.** The first signal ends the reads at once. A review or fix that runs finishes and delivers its result, then the command stops, reports `disposition=stopped` and exits `1`, unless that delivery reached verified Ready. A second signal cancels the running agent (`disposition=canceled`). In both cases the command cleans up its disposable worktrees, reports retained worktrees and preserved refs, and releases the lock.

**Work finished during a shutdown.** Turns that were admitted before the first signal finish, and the factory delivers their results without starting the next step:

- **Draft published.** A coder that finishes after scheduling stopped still gets its PR validated, pushed and published with labels. With a reviewer it is a Draft, and the factory saves a round 1 record with `unstarted_review` and logs `run resume --pr to start its review`. Without a reviewer it is a normal PR for human review. A failed turn, refused publication, failed push or a conflict that needs a repair turn publishes nothing. The log names the worktree and branch, and uncommitted edits and commits stay there.
- **Review or fix.** A request for changes saves its verdict, posts and confirms the comment and logs `run resume --pr to start its fix`. At the last round the usual escalation follows. An approval posts its comment and marks the PR Ready when the head and conflict checks pass. A finished fix is validated, committed and pushed, and the log says `run resume --pr to start the next review`. If the comment cannot be confirmed, its intent stays `pending` and the review ends before Ready, a fix or an escalation. A later `resume` reads a pending comment back instead of posting it again. A pending comment that GitHub does not show needs manual handling.
- **Repair or archive.** A conflict or CI repair is validated and pushed as usual. With a reviewer the PR returns to Draft, no review starts, and the factory saves a round 1 record and logs `Draft PR repaired during shutdown; run resume --pr to start its review`. A repair or CI turn that was not admitted returns no PR to Draft and starts no CI rerun. An archive turn publishes its archive PR and skips the merge wait. The Milestone stays open, and the next start monitors that PR and creates no other.

### Resume admission mailbox

A running continuous factory accepts local resume requests through `resume-mailbox/` next to `factory.lock`. `--once` and foreground resume skip the mailbox.

- The owner publishes a fresh generation in `owner.json` while it holds the lock and scans once per second, independently of discovery, idle reconciliation and quota waits. A client submits once after lock contention. The request binds a random ID, the repository, PR, full observed SHA and a 30-second deadline to that generation.
- The scheduler returns busy for occupied capacity, an in-flight request or worker for the same PR, an active worker for the linked issue, idle reconciliation or a coder quota pause. It reserves the issue, PR and one slot together before it acknowledges. After Ready, the owner keeps the claims during monitoring. In bounded mode an accepted handoff frees the slot after cleanup.
- An accepted worker runs even if the acknowledgement write fails. The telemetry writer records `resume_accepted` and `resume_outcome` in the run's `events.jsonl`, with request ID, PR, head, step, round and a reason code.
- A lost, invalid or late reply, or a canceled wait, leaves admission `unconfirmed`. The published request stays eligible until its deadline. The owner consumes each request at most once and never replays requests after a restart. After a crash of the owner, a client can wait up to 30 seconds and report `unconfirmed`.
- Files are versioned JSON of at most 1 KiB, published by atomic rename. Symbolic links, changed paths and unexpected fields are rejected. The mailbox assumes a private local state directory used only by the same user. Expired files are removed one minute after their deadline.

## Dashboard

The telemetry writer renders one self-contained dashboard from the same snapshots. It has no network dependency: HTML, CSS, JavaScript and the icon are embedded in the binary. The page follows the system light or dark theme until you pick one, and it fits screens from 360 CSS pixels wide. Both views are read-only. Their controls are local only. See the [Factory Panel design reference](design/README.md) for layout, navigation, theme and live-update behavior.

| View | How to get it | Content |
|---|---|---|
| Offline file | Always: `dashboard.html` next to `state.json` (`<state>/dumb-factory/<owner>/<repo>/dashboard.html`) | A timestamped snapshot. Open it from disk, also when the factory is stopped. |
| Live page and API | Only with `--ui <host:port>`, for example `--ui 127.0.0.1:8080`: `GET /` and read-only JSON at `GET /api/status` | The same data. The page polls every 5 seconds and counts down to the next attempt of a paused provider. |

The dashboard has three sections:

- **Now** shows what needs attention, one card per slot, waiting PRs, provider limits and a Today summary. A slot card shows the task, current worker and model, elapsed time, PR, branch, log path, progress and a stage rail. A card reads `waiting` while its provider is paused. A run that released its slot to wait for a merge appears under **Waiting PRs** (`waiting` in `state.json` and in the API). Needs attention appears only while a slot waits for a paused provider or a limit window is ahead of pace.
- **History** lists finished tasks (10 per page, with a status filter and sorting) above a release outcomes tab. Open a task row to see its task page at `#task=<cycle_id>`: status, stage rail, cost, tokens, steps, elapsed time, where the time went, review rounds and the execution timeline. Work without a recorded step reads `unknown` or `partial`, never `0s`. Transcript contents and comment bodies are never embedded.
- **Usage** shows a seven-day trend of cost or tokens, a breakdown by provider, model and role, all-time totals and task usage.

Every metric shows its coverage, and `unknown` never reads as zero. Every status has a glyph and a word. A value that the factory does not collect yet is drawn as `no data yet`.

- **Stopping.** From the first shutdown signal, a banner reads `◐ Stopping` with the time of the signal and the slots that still work. The final offline file reads `○ Stopped`. The API reports `factory_status` (`running`, `draining` or `stopped`) and `draining_since`.
- **Provider limits.** Each provider, or model group with its own quota, has a row with the used share of the five-hour and weekly windows, reset and observation times and the provider status. A window is ahead of pace when its used share exceeds the elapsed share, is at least 10% and below 100%, and the projected limit time falls before the reset. A reading older than 30 minutes marks its row `stale`. A row without a reading shows `no data yet`. A paused row adds the reason, next attempt and affected slots. Limits are display only: they never pause, resume or delay work. Only a verified usage limit pauses a provider (see [Provider quota pauses](./tool-setup.md#provider-quota-pauses)).
- **Limit readings.** Claude limits come from runs and, in continuous mode, from background reads. Codex limits come from background reads. Antigravity is read only when `provider_limits.providers` lists it. `limits.json` keeps the last reading across restarts, and an older reading never replaces a newer one. A failed read keeps the last reading and doubles that provider's interval, up to two hours. Account identifiers, plan, credits and provider output are never stored, shown or logged. See [Provider limit reads](./tool-setup.md#provider-limit-reads) for configuration, failure reasons and sign-in steps.
- **Provider availability.** The API `providers` array and `state.json` name every configured coder and reviewer provider. `status` is `paused`, `probing`, `recovered`, `available` or `unknown`. A pause stored by an earlier process is history and leaves the provider `unknown`. `reason_code` is `quota`, `rate_limit`, `authentication` or `unknown`. A pause never counts as a task failure.
- **Release outcomes.** A release version is `published` when its GitHub Release is published and not a draft. It is `failed` when its latest publication attempt failed or timed out, `in_progress` while an attempt runs, `escalated` when it was handed to a human, and otherwise `unknown`. A version is escalated for one of two reasons. A hold: its open archive PR `spec/archive-milestone-N` has the `automation-stopped` or `needs-human-review` label. A stall: the factory failed to complete its milestone 5 times in a row (see [Milestone completion retries](#milestone-completion-retries)). A published release always wins, and an escalation also ends when the milestone is closed or a new publication attempt starts. The API returns versions in `releases` with their attempts, the milestone and its merged PRs, and `escalation_reason` as a short fixed sentence.
- **Release coverage.** The factory reads Releases, `release.yml` runs, milestones and merged PRs with read-only `gh` queries at most every 10 minutes and backs off on rate limits. Scheduling never waits for this read. `releases.json` keeps the result across restarts. `releases.state` is `unavailable` until Releases were read successfully once, and `stale` when a later read failed. Each source (`releases`, `attempts`, `milestones`, `pull_requests`, `escalations`) reports `state`, `reason` (`forbidden`, `not_found`, `rate_limited`, `incomplete`, `retention`, `limit` or `error`), `checked_at` and `complete_at`. Without Actions access, attempts stay unavailable, so no version is reported as failed. A failed or partial read never gives an empty or shortened list. `null` means not collected. An offline file makes no requests.
- **Freshness.** The factory writes `dashboard.html` atomically at startup and after every recorded change: a run start, a stage or step transition, a progress note, a limit reading, a provider pause or recovery and the final `stopped` snapshot. In continuous mode it also writes after every limit-read pass, so old readings turn `stale` on an idle factory. The 10-second heartbeat refreshes only `state.json`. To tell a stale view from a stopped factory, compare the page's `generated at` time with the heartbeat in `state.json`. `updated_at` is the time of the last material data change. When a live poll fails, the page keeps the last content and shows `Connection lost`. An offline file never implies live recovery.
- **Reconnection.** The live tab follows the server at the same address, also after a restart (`instance_id`, `repository` and `version` in `/api/status`). After a binary update the page reloads itself and keeps the address and theme. A tab that was opened before this behavior existed must be reloaded once by hand.
- **No port by default.** Without `--ui`, the factory binds no port. With `--ui`, it binds exactly the address you give, after it takes the repository lock, so a duplicate launch never opens a port. The server has **no authentication**. Use a loopback address such as `127.0.0.1:8080`, because `:8080` listens on every interface. Give each repository that runs at the same time its own address. A malformed address exits with code `2`. The bound address is stored in `state.json`.
- **Private output.** Both views escape their text. They show the path of each transcript, never its content, and no prompts or raw harness output.
- **Failures never stop work.** If the factory cannot write `dashboard.html` or cannot bind the `--ui` address, it logs one warning per failure streak (an error for the bind failure) and keeps processing issues. If telemetry is disabled, it ignores `--ui` with a warning.
- **Shutdown.** During a drain the live dashboard keeps serving until the last admitted turn delivers its result. Then the server stops (in-flight requests get 5 seconds), the writer writes the final snapshot and `dashboard.html`, and the factory removes the runtime directory and releases the lock.

### Dashboard metrics

The offline file, the live page and the `tasks` object of `GET /api/status` read the same snapshot. The API keeps its run fields (`active`, `waiting`, `recent` and `aggregates`) next to `tasks`.

| Term | Definition |
|---|---|
| Task | One cycle of work on an issue or on a milestone archive, keyed by `cycle_id`. Retries, resumed runs, review rounds, fixes, conflict repairs and the merge wait of the same work belong to one task. |
| Task outcome | `succeeded` requires verified delivery: a merged PR (`reason` `merged`) or, for an archive, revalidated no-work evidence (`no_work`). `failed` with `reason` `closed` means the PR was closed without a merge. Otherwise the outcome follows the latest run: `running`, `waiting` (a Ready PR monitored after its slot was released), `failed`, `escalated`, `interrupted` or `unknown`. |
| Physical runs | One `run.json` per attempt. `aggregates.runs` and the **Physical runs** tile on Usage count runs. History and `tasks.counts` count each task once, and runs are grouped into tasks before the history limit (50 by default) applies. |
| Executions | Distinct harness invocations of a task, including an active one. A retry or the first call after a quota pause is a new execution. |
| Logical steps | Distinct occurrences of one stage and round of the task. A retry or resume within the same occurrence adds none. |
| Stage rail | A fixed sequence per workflow: Prepare, Code, PR, Review, Ready and Merge for an issue, and Prepare, Archive, PR and Merge for an archive. A stage is `pending`, `active`, `waiting`, `done`, `failed`, `stopped`, `skipped` or `unknown`. A conflict repair activates Code (or Archive) again. |
| Retry cause | Why a run repeated earlier work: `preparation`, `worker_failure`, `quota`, `review_feedback`, `conflict`, `interruption`, `shutdown`, `manual_retry` or `unknown`. A planned review round is not a retry. |
| Elapsed | Wall-clock time from the start of the first run to the latest effective update. Open work counts to the snapshot time and reads `so far`. |
| Worker time | Sum of coder and reviewer step durations. Overlapping work is summed, so it can exceed elapsed time. |
| Host time | Sum of host step durations, such as the merge wait. |
| Elapsed Ready wait | Time from Ready to merge, closure, a repair or the next run, excluding intervals in which a worker ran. CI and human review may overlap it. |
| Merge state | `confirmed merged`, `merge inferred` (a legacy summary that reports a merge), `closed without merge` or `merge not confirmed`. |
| Usage | Steps, cost, and input, output, cache read, cache write and reasoning tokens summed over a task's executions. A step belongs to the PR its run was delivering when the step started. Other steps stay **Unattributed**. |

- **Coverage.** Each usage value shows `measured/eligible`. Coder and reviewer executions are eligible. Host steps never are. Each counter has its own coverage. A value measured on every eligible execution is complete. A value measured on some is `partial` and sums only those executions. A value measured on none reads `unknown`. A measured `0` is a real zero. Reported subsets, such as cache reads within input tokens, are never added to their totals.
- **Counters by provider.** Cache read, cache write and reasoning counters come only from providers that report them. ACP thought tokens count as reasoning. A resumed turn that updates the same execution replaces its counters, so a cumulative report is not counted twice.
- **Legacy records.** Summaries from before cycle identities have no `cycle_id`. The writer infers a task from a bound PR first, and from the branch or title only when the match is unambiguous. Otherwise each run is its own task. Inferred tasks show `inferred`. The factory never infers times or causes from summary text.

## Overview of all factories

`dumb-factory hub --ui <host:port>` serves one page with every factory of the current user on this machine, for example `dumb-factory hub --ui 127.0.0.1:8090`. It is a separate process that you start and stop on its own. It works from any folder and needs no repository, configuration file, `git` or `gh`. It only reads the state directory. It takes no repository lock, writes no file and has no control that affects a factory. A hub that stops or crashes does not affect them.

- **Repositories.** The hub checks the state directory every 2 seconds and lists each repository whose `state.json` names it. Repositories appear and disappear on an open page without a restart. A repository that you no longer use stays as `stopped`. Delete its state directory to remove the row. A damaged or newer-version file keeps its row with unknown values.
- **Factory state.** `active`: the last heartbeat is at most 60 seconds old. `◐ stopping`: such a factory received its first shutdown signal and drains. It counts as active in the totals and the Active filter. `stopped`: an orderly stop. `no signal`: a factory that did not stop sent no heartbeat for more than 60 seconds, or its heartbeat lies in the future. The slots of such a factory are the last known ones.
- **Slots and Today.** Squares show the configured slots as working, waiting or free (at most 16 per row, with the number of hidden ones), and `+N PR` marks PRs that wait for a merge without a slot. Runs and cost come from `today` in [`state.json`](#state-snapshot) and match the repository dashboard. Cost reads `unknown` when no step reported it and `no data` when no step ran. A factory of an older version writes no summary, so its values are unknown.
- **Provider limits.** One block at the top shows each provider once, with the newest reading of all repositories (including stopped ones) and its time. A reading older than 30 minutes is `stale`. If repositories use different accounts of one provider, only the newest reading shows.
- **Needs attention.** A repository needs attention when it has no signal, a waiting slot, a waiting PR or a paused provider.
- **Filters** (All, Active, Needs attention, Stopped) select rows and never change the totals. The address keeps the filter, for example `#filter=attention`.
- **Updates.** The page polls `GET /api/overview` every 5 seconds. That JSON belongs to the page and can change in any release. When the hub is unreachable, the page keeps the last data and shows `Connection lost`.

A factory is not listed when telemetry is disabled, when it runs as another user or in a container, or when it uses another state directory, for example with a different `XDG_STATE_HOME`.

The hub has **no authentication** and shows every repository to anyone who can reach its port. It has no default address. Use a loopback address, or an address that only your private network can reach. A missing or malformed address opens no port and exits with code `2`. An address in use exits with code `1`. `SIGINT` and `SIGTERM` stop the hub with code `0`.

### Repository dashboards through the hub

The name of a repository opens its dashboard under `/r/<owner>/<repo>/` on the hub's port. While a factory is active or stopping and runs with `--ui`, the hub shows its live dashboard. Otherwise it shows the saved report, `dashboard.html`. A repository without a saved report answers `404`. A live page that is open when its factory stops keeps its last data and shows `Connection lost`. A saved report does not update by itself, so reload it.

Only the hub needs an address that other devices can reach. Let the factories listen on loopback, where port `0` picks a free port for each:

```sh
dumb-factory --ui 127.0.0.1:0              # in the clone of each repository
dumb-factory hub --ui 192.168.1.10:8090   # once, on the private address of this machine
```

The hub takes the address of a live dashboard from `state.json`. It connects only to an IP address of this machine, and to loopback when the factory listens on every interface. It does not use a link-local IPv6 address and shows the saved report instead. An answer counts only when it is a dashboard of the expected repository. When another program has taken the port, or nothing answers within 5 seconds, the hub shows the saved report. The hub passes no cookies, credentials or headers to a factory, serves only listed repositories and answers `404` for any other path.
