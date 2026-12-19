# Operations Reference

This document describes what `dumb-factory` stores and enforces while it runs: the repository lock, the runtime directory, the run history and the dashboard.
For installation and configuration, see [tool-setup.md](./tool-setup.md). For internals, see [architecture.md](./architecture.md).

## Repository ownership

Only one factory runs for each GitHub repository among the processes that share one user state directory on one machine. The lock does not coordinate other machines or other users. In both continuous and `--once` mode, the factory takes a nonblocking exclusive OS lock before it uses git, GitHub, worktrees or telemetry. It uses `flock` on Linux and macOS and `LockFileEx` on Windows.

| OS | Lock file |
|---|---|
| Linux | `$XDG_STATE_HOME/dumb-factory/<owner>/<repo>/factory.lock` (default `~/.local/state/...`) |
| macOS | `~/Library/Application Support/dumb-factory/<owner>/<repo>/factory.lock` |
| Windows | `%LocalAppData%\dumb-factory\<owner>\<repo>\factory.lock` |

- `<owner>` and `<repo>` are the lowercased `repo` value from the configuration. The checkout path, PID and slot do not matter. A second clone of the same repository is refused. The repositories `a-b/c` and `a/b-c` run side by side, each with its own slots.
- A duplicate launch logs `another dumb-factory process already owns this repository` and exits with code `1` before discovery. Other lock errors (for example, an unwritable state directory) also exit with code `1`, but the log does not claim that another factory runs.
- The lock stays held until the workers stop and the runtime directory is removed. The OS releases it when the process exits or crashes, so no manual cleanup is needed. The lock file stays in place and holds the last owner's PID for diagnostics only. Child processes (git, `gh`, coders) do not inherit the lock.

### Status report from a duplicate launch

On contention only, the duplicate launch reads the owner's `state.json` (next to `factory.lock`) once. It prints the last observation to stderr: snapshot age, PID, uptime, busy and total slots, each slot's issue or archive with provider, stage and elapsed time, and the dashboard address if enabled. It contacts no GitHub, starts no workers, binds no port and writes no files. Text fields have control characters removed and are length-bounded. Raw JSON, prompts and logs are never shown.

- A heartbeat at most 30 seconds old is reported as recent. An older heartbeat adds a warning that the status may be stale. The owner keeps running, and the duplicate still exits with code `1`.
- A missing, unreadable, malformed, future-dated, stopped or other-repository snapshot is reported as `Status unavailable`, without details.
- The snapshot never decides ownership. A heartbeat or PID cannot override a held lock. A new invocation that acquires the lock starts normally, even if a crashed process left a recent heartbeat.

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
- A worker removes its worktree when its work ends. This also happens when the PR was closed, the run failed or timed out, or you stopped the factory. Transcripts in `log_dir` stay.
- On exit, the process removes its own runtime directory. It never removes the directory of another process.
- At startup, the factory runs `git worktree prune`. This clears stale worktree metadata in the repository's `.git` directory. It does not delete runtime directories.
- A hard kill (`SIGKILL` or power loss) can leave a runtime directory behind. A later start does not delete it. You can delete it by hand from the cache directory when no `dumb-factory` process uses it.

For worktree details, see [Runtime Directory & Worktrees](./architecture.md#runtime-directory--worktrees).

## Run history and recovery

After it takes the lock and before the first dispatch, the factory starts one telemetry writer for the repository. Every worker slot, review round, fix, conflict repair, merge wait and archive sends updates to this writer. The writer stores them next to `factory.lock`, under `<owner>/<repo>/` of the state directory. Directories use mode `0700` and files use mode `0600`.

| File | Content |
|---|---|
| `runs/<run-id>/run.json` | Versioned summary of one run: issue or archive identity, milestone, slot, branch, PR, stage, status, timestamps and steps. |
| `runs/<run-id>/events.jsonl` | Timestamped stage, progress and step events of that run. |
| `provider-events.jsonl` | Sanitized provider quota transitions (`paused`, `deadline_extended`, `probe`, `recovered`) with the affected slots. |
| `state.json` | Heartbeat snapshot of the process and its slots. Refreshed every 10 seconds, also while idle. |
| `dashboard.html` | Offline dashboard. See [Dashboard](#dashboard). |

- **One run per attempt.** Each attempt on an issue has its own run ID. This includes a retry of the same issue and a reused slot. A run moves through `preparing_worktree`, `coding`, `publishing_pr`, `reviewing`, `fixing`, `waiting_merge` and `archiving`. The last stage is `completed`, `escalated` or `failed`. The run `status` is separate from its stage: `running`, `succeeded`, `failed`, `escalated` or `interrupted`. A run in stage `completed` has status `succeeded`. A run stopped by shutdown, or found unfinished after a crash, has status `interrupted`. It keeps the last stage it reached, so `interrupted` is a status and never a stage.
- **Steps carry identifiers.** Every harness invocation is a step with `blueprint_id` (`builtin-issue` or `builtin-archive`), `stage_id` (`implementation`, `review`, `fix`, `conflict-repair`, `archive` or `merge-wait`), `worker_id` (`coder`, `reviewer` or `host`), a one-based `attempt` within the run and stage, and the review `round`. Its events carry the same identifiers. Waiting for the merge is a `host` step. It excludes the repairs and reviews done in the meantime.
- **Quota pauses.** A shared pause is one provider transition. It never ends a run. Each affected slot keeps its run, stage and review round. The first invocation after the pause is a new attempt of the same stage and round. The wait time is stored as `wait_ms` on that step, separate from `duration_ms`. Under `--once`, the exhausted provider is recorded as one `paused` transition with its reset time. See [Provider quota pauses](./tool-setup.md#provider-quota-pauses).
- **Unknown is not zero.** Tokens, cost and turns that a provider does not report stay unknown. Aggregates show how many invocations were measured out of those eligible. A measured `0` USD differs from a missing value. Host steps do not count as invocations for metric coverage.
- **Recovery after a crash.** At startup the factory reads the stored summaries once. Runs left unfinished get status `interrupted`, keep their last stage and are not shown as active slots. An incomplete final event line is ignored. An unreadable summary is skipped with a warning. Statistics are rebuilt from valid summaries only, so no step is counted twice. Earlier provider pauses stay visible as history, but the factory does not restore a pause. A restarted factory probes the provider itself.
- **Telemetry never blocks work.** The writer uses a bounded queue and merges progress events. If storage fails or the queue fills, the factory logs a warning (once per failure streak) and keeps processing issues. If telemetry cannot start, the factory logs `telemetry disabled` and runs without history.
- **Final summaries have their own reserve.** A run's finished summary is sent once, so it is admitted against a bounded reserve that running updates and progress cannot fill. Accepted means queued, not yet stored: the writer stores it asynchronously and counts storage failures. Only a full reserve rejects a final summary. The factory then logs a separate `terminal reserve full` warning, counts it in the dropped updates, and leaves the Issue result unchanged. That run can stay `running` until the next start marks it `interrupted`. Once a run is finished, later running updates and progress for it are ignored.
- **Shutdown.** The workers stop first. Then the writer attempts every accepted update, final summaries included, and publishes a final `stopped` snapshot. A storage failure is counted but does not stop the drain. Only after that, the factory removes the runtime directory and releases the lock. Waiting for the writer is bounded (10 seconds): if storage is stuck, the factory logs `telemetry did not drain before shutdown` and continues. A process that stays alive then keeps the lock until the writer has finished and releases it in the background, so no second factory writes the same history while the first still writes. The process itself exits without waiting, and the OS releases the lock.

## Review records

For an interrupted automated review, the factory keeps one private checkpoint file per pull request. A later owner of the repository can use it to continue without repeating a completed comment, fix or push. Records are not telemetry: telemetry is best-effort history, while a record is evidence that decides which external write may happen next. Today only the ordinary issue review writes **interim** records (see below); nothing reads them yet, and the resume command will use them.

| Item | Value |
|---|---|
| Location | `<state>/dumb-factory/<owner>/<repo>/review-records/pr-<N>.json`, next to `factory.lock`, never in a worktree or runtime directory. Directory mode `0700`, file mode `0600`. |
| Content | Repository, issue, PR, branch, expected head, round and its maximum, phase (`review`, `verdict`, `fix`, `push`, `approved`), the validated verdict with reviewer provider, model and structured findings, the intended fix commit, and the external effects of the round with their key, state (`pending`, `confirmed` or `absent`) and confirmed comment ID. Raw agent output, transcripts, prompts, credentials and paths are never stored; unknown fields make a record invalid. |
| Bounds | 1 MiB per file, 256 records per repository, 100 findings (4 KiB per comment), 8 KiB summary, 32 effects, at most one pending, 20 rounds. |

- **Ownership.** All access goes through the held repository lock. A record whose repository or PR differs from the lock and file name is refused. After `Release`, every call fails; `Release` waits for running calls, so no write lands later. Reads and writes of different PRs do not wait for each other.
- **Writes.** Each save replaces the file atomically (private temporary file, flush, rename, directory flush) and must name the revision it read, so concurrent savers cannot overwrite each other. The issue and branch never change, the round never decreases, the round budget never grows, and within a round no effect is dropped and a `confirmed` one never changes. Intent is saved before an external write and the confirmation after it. An effect proven not applied (for example a rejected push) is saved as `absent`, which keeps its identity and lets the round retry the same key as `pending` or start another effect. The caller may use `absent` only with definitive evidence that the write did not happen; an ambiguous write stays `pending` until a read settles it. An `absent` effect is never confirmed directly and a `confirmed` one never changes.
- **Lifetime.** A record is created at the first checkpoint of a review and survives crashes and restarts. Startup, age, corruption and telemetry cleanup never remove it. Only a confirmed terminal outcome of the PR (Ready, merged or closed) retires it. Retiring a missing record succeeds, so a retry after a crash is safe.
- **Failing closed.** A missing record is reported distinctly from every other state. Corrupt, truncated, unknown-version, oversized, foreign-identity and symlinked files, and a records directory that was removed or replaced after start, all stop automated recovery of that PR and are never replaced by a save or treated as legacy history. A person can inspect the file. A confirmed terminal outcome may retire a corrupt, oversized or unknown-version record. A record that lacks or garbles its repository or PR is damaged, not foreign; any valid repository or PR naming another one keeps it foreign, and it is never retired.
- **After a crash.** The next owner removes leftover temporary files of an interrupted write; the previous record is intact. Durability against power loss is best effort (flush of the file and its directory).
- **Interim records.** The ordinary review of an issue PR (continuous mode and `--once`, only while a reviewer is configured) records two points: the verified start of a round, before the reviewer runs, and the validated verdict, after the head checks and before the review comment. The verdict keeps the reviewer provider and model as the comment names them, the summary and every finding. A round repeated on a new head after a conflict repair and a call repeated after a provider quota pause stay in the same round; only the repair rewrites the start, with the new head and without the invalidated approval. A confirmed Ready, or a merge or closure the review observed itself, retires the record. Every other end (escalation, quota stop, shutdown, failure) leaves it. These records carry `"interim": true`: they hold only the `review` and `verdict` phases and only comment effects, because pushes, labels and promotion are not tracked yet. They show that a review started or reached a verdict and which review or escalation comment was intended or confirmed, never which push, label or promotion followed, so they never authorize an automatic replay (`ReviewRecord.ReplayEligible` is false) and nothing may act on them without a person.
- **Comment effects.** The review comment of a round and the escalation note carry an invisible marker as the last line (`<!-- dumb-factory:review-effect df:v1:<kind>:<sha256> -->`, see `ReviewMarker`); the visible text is unchanged. The key hashes the repository, PR, full reviewed head, round and kind. The intent is saved as a `pending` effect before the single post, which keeps its existing lost-response check and is never repeated. After a post that reported success, one read of the account and head and one bounded read of the verified history, both under one deadline of at most the gh command timeout (2 minutes), must find exactly one unedited comment of the authenticated account with exactly that body; its opaque comment ID is then saved and the effect is `confirmed`. A review repeated on a new head after a conflict repair keeps the effects of the round; a new round starts without them. The escalation of a round is marked only when this run saved that round's verdict or start; an escalation before any verified round start, or after a conflict repair pushed a head that the record does not name (also when the same repair gate then failed) and before the new start, is posted plain. Without a checkpoint, or after checkpointing stopped, comments are posted exactly as before and nothing extra is read.
- **Unconfirmed comments.** A failed or lost post, a read that failed, was canceled or timed out, a marker that is absent, duplicated, edited, quoted or written by another account, or a failed save leaves the intent `pending`, never marks it `absent`, logs one fixed-text warning (never comment text, authors or IDs) and stops all further records of the run. The review continues unchanged, never posts the comment again and is not canceled by the deadline. A shutdown leaves the intent pending without a warning. Reviewer text that holds marker text is posted plain and stops checkpointing. A confirmed Ready, merge or closure still retires the record, pending intent included, because the PR no longer needs review.
- **Interim limits.** The run never overwrites or retires a record it did not create: an earlier record of the PR, readable or not, is left as it is and that run does not checkpoint. It retires only the last revision it saved itself; a record that is already gone needs nothing, and one that changed or cannot be read stays. The conflict re-review after Ready and the idle conflict reconciler write no records, and no comment effect is recorded for them. Escalated and interrupted PRs keep their record until a later confirmed outcome retires it, which nothing does yet, so stale records count against the 256 limit. A review that does not fit the bounds (more than 20 rounds, more than 100 findings, a finding over 4 KiB or a summary over 8 KiB) stops checkpointing instead of truncating.
- **Persistence failure.** If a record cannot be opened or written, the factory logs one warning per run with a fixed reason (never record content, findings or paths from the error) and stops checkpointing that run. The review continues unchanged and reaches the same outcome. If the store cannot be opened at startup, reviews run without records.

## Dashboard

The telemetry writer renders one self-contained dashboard from the same snapshots. It shows active slots with stage and progress, recent runs with PR links and transcript paths, cost, token and duration cards with metric coverage, and provider quota pauses. HTML, CSS and JavaScript are embedded in the binary. The dashboard needs no network access, CDN or build step.

| View | How to get it | Content |
|---|---|---|
| Offline file | Always: `dashboard.html` next to `state.json` (`<state>/dumb-factory/<owner>/<repo>/dashboard.html`) | A timestamped snapshot. Open it from disk, also when the factory is stopped. |
| Live page and API | Only with `--ui <host:port>`, for example `--ui 127.0.0.1:8080`: `GET /` and read-only JSON at `GET /api/status` | The same data. The page polls every 5 seconds and counts down to the next attempt of a paused provider. |

- **No port by default.** Without `--ui`, the factory binds no port. With `--ui`, it binds exactly the address you give, after it takes the repository lock. A duplicate launch never opens a port. The server has **no authentication**. Use a loopback address such as `127.0.0.1:8080`. An address such as `:8080` listens on every interface. Give each repository that runs at the same time its own address. A malformed address exits with code `2`. The bound address is stored in `state.json` and shown in the status report of a duplicate launch.
- **Freshness.** The factory writes the file atomically (temporary file, then rename) at startup and after every recorded change: a run start, a stage or step transition, a progress note, a provider pause or recovery, and the final `stopped` snapshot. The 10-second heartbeat refreshes only `state.json`. An idle or waiting factory therefore shows the time of its last change. To tell a stale view from a stopped factory, compare the page's `generated at` time with the heartbeat in `state.json`. An offline file never implies live recovery. It lists pauses with their observation time and absolute deadlines.
- **Private output.** Both views escape their text. They show the path of each transcript, never its content. They show no prompts and no raw harness output.
- **Failures never stop work.** If the factory cannot write `dashboard.html` or cannot bind the `--ui` address (for example, the address is in use), it logs one warning per failure streak (an error for the bind failure) and keeps processing issues. Telemetry history is not affected. If telemetry is disabled, the factory ignores `--ui` and logs a warning.
- **Shutdown.** On `SIGINT`, `SIGTERM` or the end of a `--once` batch, the workers stop first. Then the live server stops (in-flight requests get 5 seconds), the writer drains and writes the final snapshot and `dashboard.html`, and the factory removes the runtime directory and releases the lock.
