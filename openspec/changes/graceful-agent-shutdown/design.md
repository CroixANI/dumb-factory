# Design

## Context

Pool already waits for slot completions. Today the signal context also cancels subprocesses and ACP submissions. Returning early can discard edits during deferred cleanup. The planned Ready watcher and reusable ACP sessions also own work outside individual CLI lifetimes.

## Goals / Non-Goals

Drain every admitted turn through durable local handoff. Keep human merge control. Leave automatic replay of ambiguous actions and service installation out of scope.

## Decisions

- Give each factory or foreground resume invocation one controller with Scheduling(), Execution(), Drain(), Abort() and Start(fn). A buffered signal channel drives it. Drain closes admission and cancels scheduling. Abort also cancels execution. Keep trace and round values on the execution path.
- Serialize Drain with short reservations and CLI Start, never Wait or pipe I/O. Admit each ACP prompt at the session queue boundary. A handshake grants no turn. Cover initial implementation outside providerGate.invoke as well as all retries. Release unused permits and close idle sessions.
- Replace fixed coder, reviewer and ACP turn deadlines with abortable execution from turn start. Existing deadlines cannot be extended after the first signal. Keep finite handshake, host command and cleanup limits. Cancel discovery, merge polling, quota sleeps and watcher queues immediately.
- Parse and consume results before checking the next stage. Allow bounded local validation and preservation. Save unpublished commits under local refs and retain dirty worktrees through both slot and manager cleanup. Record uncertain remote writes for later reconciliation. Keep unverified verdicts pending until fresh head and base checks succeed.
- Atomically persist repository, issue or archive identity, stage, attempt, revisions, result, recovery location and next action outside worktrees. Reconcile before dispatch. Reuse review records where applicable. A telemetry queue alone can drop updates.
- Join workers, watcher, mailbox and idle work before closing the single writer and releasing the repository lock. Show draining duration and outstanding roles. Separate turn success from a paused run. A clean drain exits successfully unless a real failure occurred.

## Risks / Trade-offs

An unresponsive agent can delay exit indefinitely. Report progress and support a second signal. Isolate child process groups on Linux and macOS and use Windows console process groups. Test forced termination of descendants. OS shutdown or external kills may still interrupt work. Document why TimeoutStopSec=2s defeats draining and how Linux operators can use KillMode=mixed and TimeoutStopSec=infinity with a manual abort procedure.
