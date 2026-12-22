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
- Atomically persist repository, issue or archive identity, stage, attempt, revisions, result, recovery location and next action outside worktrees. Reconcile before dispatch. Reuse review records where applicable. A telemetry queue alone can drop updates.
- Join workers, watcher, mailbox and idle work before closing the single writer and releasing the repository lock. Show draining duration and outstanding roles. Separate turn success from a paused run. A clean scheduler drain exits successfully unless a real failure occurred.

## Risks / Trade-offs

An unresponsive agent can delay exit indefinitely. Report progress and support a second signal. Isolate agents and all host commands involved in execution, verification, publication or preservation (including direct Git calls) in child process groups on Linux and macOS and use Windows console process groups. Test forced termination of descendants. OS shutdown or external kills may still interrupt work. Document why TimeoutStopSec=2s defeats draining and how Linux operators can use KillMode=mixed and TimeoutStopSec=infinity with a manual abort procedure.

## Recovery boundaries

Use a bounded preservation context independent of both signals for completed outcomes. Before a remote write, record intent and serialize launch with drain. Give started writes their finite execution budget under Execution. On abort or lost acknowledgement keep unresolved intent for readback. Protect the checkout before destructive cleanup, even if storing a checkpoint fails. Quarantine unclassified leftovers on restart.

Startup reconstructs claims and reports pending work. Review continuation requires explicit resume with fresh authorization. Other unpublished results require manual reconciliation. Never replay a mutation on startup. A standalone resume stopped short of verified completion reports paused-by-shutdown and exits 1.

### Manual handoff without a PR

Report the pending ID and recovery path on shutdown and startup. After exporting work or publishing it manually, the operator runs `dumb-factory recover --ack <pending-id>` with the scheduler stopped. This acknowledges custody, never successful delivery. Under the repository lock verify the exact immutable record, workspace identity and fingerprint, reconcile uncertain writes by fresh readback and reject active writers or review records. Persist the acknowledgement before releasing its reservation. Rebuild reservations from durable state after a crash. Keep ordinary PR claims and independent edit protections. Require manual relocation of any retained checkout before reusing its path. Report unresolved evidence and refuse ambiguous acknowledgements.

### Windows process ownership

Use a Windows Job Object with kill-on-close via standard-library syscall bindings in addition to console groups. Assign children before they can spawn descendants, disable breakaway and prevent job handle inheritance. Refuse launch if containment fails. On abort terminate the execution job and confirm zero active processes before treating the checkout as stable. Run bounded preservation separately. If termination cannot be verified on any platform, persist quarantine before unlocking and prevent reuse or acknowledgement until writers are confirmed gone.
