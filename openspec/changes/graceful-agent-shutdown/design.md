# Design

## Context

Pool already waits for slot completions. Today the signal context also cancels subprocesses and ACP submissions. Returning early can discard edits during deferred cleanup. The planned Ready watcher and reusable ACP sessions also own work outside individual CLI lifetimes.

## Goals / Non-Goals

Drain every admitted turn through durable local handoff. Keep human merge control. Leave automatic replay of ambiguous actions and service installation out of scope.

## Decisions

- Give each factory or foreground resume invocation one controller with Scheduling(), Execution(), Drain(), Abort() and Start(fn). A buffered signal channel drives it. Drain closes admission and cancels scheduling. Abort also cancels execution. Keep trace and round values on the execution path.
- Serialize Drain with short reservations and CLI Start, never Wait or pipe I/O. Admit each ACP prompt at the session queue boundary. A handshake grants no turn. Cover initial implementation outside providerGate.invoke as well as all retries. Release unused permits and close idle sessions.
- Keep normal coder, reviewer and ACP limits via cancel causes and per-turn timers. Serialize timeout callbacks with Drain. Disarm all active turn timers on drain and make queued callbacks recheck state under the same lock. Preserve earlier timeout causes. Keep finite handshake, host command and cleanup limits. Cancel discovery, merge polling, quota sleeps and watcher queues immediately.
- Parse and consume results before checking the next stage. Allow bounded local validation and preservation. Save unpublished commits under local refs and retain dirty worktrees through both slot and manager cleanup. Record uncertain remote writes for later reconciliation. Keep unverified verdicts pending until fresh head and base checks succeed.
- Atomically persist repository, issue or archive identity, stage, attempt, revisions, result, recovery location and next action outside worktrees. Rebuild claims before dispatch. Reuse review records where applicable. A telemetry queue alone can drop updates.
- Join workers, watcher, mailbox and idle work before closing the single writer and releasing the repository lock. Show draining duration and outstanding roles. Separate turn success from a paused run. A clean scheduler drain exits 0 with or without pending work. Discovery canceled by the first signal is not a failure, while an error that occurred before the signal remains one.

## Risks / Trade-offs

An unresponsive agent can delay exit indefinitely. Report progress and support a second signal. Isolate agents and all host commands involved in execution, verification, publication or preservation (including direct Git calls) in child process groups on Linux and macOS and use Windows console process groups. Test forced termination of descendants. OS shutdown or external kills may still interrupt work. Document why TimeoutStopSec=2s defeats draining and how Linux operators can use KillMode=mixed and TimeoutStopSec=infinity with a manual abort procedure.

## Recovery boundaries

Use a bounded preservation context independent of both signals for completed outcomes. Before a remote write, record intent and serialize launch with drain. Give started writes their finite execution budget under Execution. On abort or lost acknowledgement keep unresolved intent for readback. Protect the checkout before destructive cleanup, even if storing a checkpoint fails. Quarantine unclassified leftovers on restart.

After a clean stop, forced stop or crash, startup only reconstructs claims and reports pending work. A saved next action is information for the operator and never authorizes dispatch. Review continuation requires explicit resume with fresh authorization. Other unpublished results require manual handling. Never replay a mutation on startup. A standalone resume stopped short of verified completion reports paused-by-shutdown and exits 1.

### Quarantine without a checkpoint

Under the repository lock and before pruning Git metadata or dispatching work, scan only owned runtime and slot locations. Skip checkouts already covered by a recovery record or proven retained-edit protection. For each unclassified checkout atomically create or reuse a record keyed by repository, clone and checkout identity. Derive that identity from the managed path, Git registration and filesystem identity, never from HEAD or file contents. Assign a durable pending ID, save the content fingerprint separately and mark the attempt unknown. If persistence fails, keep the checkout intact, report its path and fail startup before dispatch. Retry discovery on the next start.

A checkpoint that does not durably record writer termination is also quarantined after a crash, under its recorded attempt. An unknown attempt stays unknown through every command. Recovery never invents one.

Derive the target only from the managed location, Git registration or a matching durable record. A known target blocks only itself. With an unidentified target, report the pending ID, checkout identity and path, then exit 1 before dispatch and release the lock so the operator can run `recover`.

### Recovery commands

Run these with the scheduler stopped. Each command takes the repository lock and checks the immutable pending ID and repository. A known attempt must match the record. For an unknown attempt the checkout identity takes its place.

| Command | Unknown attempt or target | Effect |
|---|---|---|
| `recover --confirm-stopped <pending-id>` | Unknown attempt requires `--checkout <reported-identity>` | Clears writer quarantine only |
| `recover --ack <pending-id>` | Unidentified target requires `--target issue:<number>` or `--target archive:<milestone>` | Replaces the pending reservation with a manual hold |
| `recover --requeue <pending-id>` | Unidentified target requires `--accept-unknown-target` and needs no prior hold | Releases the hold or the unidentified-target block |

Writer quarantine must be cleared before `--ack` or `--requeue`. Reject known live writers and a foreign or replaced checkout at the recorded path. A changed fingerprint alone does not block `--confirm-stopped`. If the checkout is missing or moved, `--confirm-stopped` and `--ack` each require `--accept-workspace-change`, so a removed checkout cannot leave quarantine permanent. Reject a supplied target that conflicts with recorded evidence.

An unknown attempt has no trustworthy write history. Before `--ack`, read back branches and PRs for the target. Refuse acknowledgement if readback fails and report any publication found, without inferring delivery. If evidence links the checkout to a PR review, reject `--ack`, keep the record pending and direct the operator to explicit resume after clearance. If resume refuses, the PR and checkout stay with the operator.

Requeue with an unknown target records that the operator safeguarded the work. It keeps the checkout protected and prevents later scans from blocking on the same record. It restores ordinary eligibility without overriding any other claim, hold or quarantine.

### Manual handoff without a PR

Report the pending ID and recovery path on shutdown and startup. After exporting work or publishing it manually, the operator runs `dumb-factory recover --ack <pending-id>` with the scheduler stopped. This acknowledges custody, never successful delivery. Apply the identity checks above, reconcile uncertain writes by fresh readback and reject active writers or review records. Compare the saved checkout fingerprint with current evidence. If changed, moved or missing, report the difference and require an additional explicit `--accept-workspace-change` on acknowledgement. Never follow a replacement path or remove data through this command. Preserve independent edit protections.

Atomically replace the pending reservation with a durable manual hold on the issue or archive target. Rebuild holds before scheduling on every restart. Release the hold only on verified transfer to a matching PR claim, target closure or explicit `recover --requeue <pending-id>` under exclusive ownership. The requeue command starts nothing itself. It only makes the target eligible for ordinary scheduling on the next factory start, subject to all normal checks, and never replays the saved result. Report the hold and release options to the operator.

### Unix process ownership

On Linux and macOS terminate the owned process group on abort. Descendants can leave it via setsid or setpgid. An empty group cannot establish that all writers stopped. Persist quarantine by default for forcibly stopped agent workspaces before releasing ownership. Keep it across restarts. After independently stopping escaped writers the operator runs `recover --confirm-stopped <pending-id>` under the repository lock. Apply the identity checks above, refuse known live writers and record the attestation durably. This removes only writer quarantine, leaving custody, review, pending outcome and cleanup safeguards intact.

### Windows process ownership

Use a Windows Job Object with kill-on-close via standard-library syscall bindings in addition to console groups. Assign children before they can spawn descendants, disable breakaway and prevent job handle inheritance. Refuse launch if containment fails. On abort terminate the execution job and confirm zero active processes before treating the checkout as stable. Run bounded preservation separately. If termination cannot be verified on any platform, persist quarantine before unlocking and prevent reuse or acknowledgement until writers are confirmed gone.
