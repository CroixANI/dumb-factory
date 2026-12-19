# Design

## Context

Discovery in main.go skips issues with open PRs. The review loop releases its slot on technical escalation. Idle conflict recovery excludes Drafts and human handoffs. The quota change retains live workers in memory. An explicit recovery therefore needs a separate admission path and evidence that outlives the worker.

## Goals / Non-Goals

**Goals:** Resume the same branch under one repository owner, including after process death. Preserve operator control, review limits and completed side effects.

**Non-Goals:** No automatic reclaim on startup, arbitrary PR editing, new provider selection, CI retries, merge operation or general agent session restoration. No change to release 0.0.6 scope.

## Decisions

### Dispatch through the repository owner

Reuse the dashboard change's repository identity, private state directory and OS-backed factory.lock. A free lock permits a targeted foreground worker with normal repository configuration. Other lock errors fail closed. On contention use a local file mailbox so Linux, macOS and Windows share one protocol without ports or OS signals. A signal alone carries neither PR identity nor an acknowledgement.

The continuous owner publishes a fresh random generation while accepting requests. A client binds a random request ID, repository, PR number, observed SHA and 30-second deadline to that generation. Publish bounded, owner-only JSON by atomic rename inside the state directory. Never accept paths, commands, credentials or provider settings. Reject symlinks, malformed input, stale generations and expired requests. A once-per-second scheduler check runs independently of issue discovery and idle reconciliation.

Serialize admission with the existing issue and PR registries, including merge monitors. Reserve both identities and one free slot before acknowledging. Recheck the deadline at admission. Return busy immediately on contention for capacity. The client waits up to the deadline for a matching atomic reply. A lost reply means unconfirmed, since an accepted worker may already be running. Never replay requests across generations. Reap expired files after a grace period. Record acceptance and outcome through the single telemetry writer with request ID, PR, SHA, step, round and sanitized reason.

### Recover trusted evidence

Read all pages of comments, issue links and timeline events with bounded host commands. Verify the authenticated factory account, PR author, agent attribution, branch identity, issue linkage and current GitHub state. A label alone proves neither ownership nor intent. Refuse forks, multiple competing claims, unresolved human review requests, explicit holds and exhausted rounds. A new technical retry cannot increase the recorded maximum. Apply a lower configured maximum conservatively.

For legacy Drafts, parse the exact host formats from FormatReviewComment and the fixed escalation template. Require consistent ordered rounds, full SHA, matching finding count, trusted authorship and a corresponding technical escalation. For #116 the actionable comment precedes the escalation. Only treat a label as automatic when its timeline event matches that handoff and no later intervention supersedes it. Reject edited, truncated, ambiguous or spoofed records. Pass findings as untrusted data through the existing fix prompt. A legacy record that cannot prove the next step requires manual handling.

### Checkpoint and reconcile

Have the owner atomically persist versioned recovery records separately from best-effort telemetry for normal and resumed reviews. Include repository, issue, PR, branch, expected head, round/maximum, phase, validated verdict and finding references, comment IDs, intended commit and pending effect key. Limit size and permissions. Exclude raw transcripts, prompts and credentials. Retire completed records on Ready, merge or close. A corrupt record blocks automated recovery. Never silently downgrade it to legacy parsing.

| Last confirmed evidence | Next action |
| --- | --- |
| Review started, no verdict | Review the same SHA and round |
| Valid verdict stored, comment missing | Publish that round once |
| Changes requested with budget left | Run Developer in a verified worktree |
| Fix commit recorded, remote still at reviewed head | Verify the retained commit and push a fast-forward |
| Remote equals the recorded fix SHA | Review the new head at the next round |
| Approval and comment confirmed for current SHA | Complete handoff cleanup and promotion only |

The pure decision (`DecideResume`) applies the table to a covered record and fresh reads, one step at a time: the executor performs it, revalidates, reads again and decides again. It refuses instead of guessing when the record, the comments and the head disagree. Write intent before each external effect and confirmation afterwards. A record is a candidate for reconciliation only when its writer positively claims that coverage; the claim lapses when the writer goes on without recording, and an unknown or missing claim is never a candidate. Even a candidate can be stale, so absence of an effect is never evidence and every candidate is compared with fresh remote reads. A record keeps the fixed reason and kind (technical or handoff) of an escalation, so a label never has to say why the factory stopped. Match comments by trusted author and stable repository/PR/head/round/effect marker. Reconcile label, head and Draft state by fresh reads after interruption. For indeterminate writes stop if success or safe retry cannot be established. A checkpoint failure during recovery stops new effects. For ordinary runs warn and disable unsafe recovery if persistence fails.

### Execute and release

Reuse PrepareBranch, the existing fix and read-only review adapters, quota coordinator and publication guards. Refuse divergent local history or a branch checked out elsewhere. Preserve existing OpenSpec marks and local work. Revalidate head, branch, holds and mergeability before writes. Do not start conflict repair from this command. Treat a provider pause as the same pending step. Keep a verified technical label until approval, then remove only that label immediately before promotion and reconcile a partial promotion on retry. Never clear a human or Change Risk hold.

On success the continuous worker enters normal merge monitoring. The targeted worker exits after Ready. On cancellation or failure release claims and slots, clean disposable worktrees only when safe, and report any retained work. Preserve unpushed commits with a local ref and retain dirty worktrees for manual recovery. A process crash requires a new explicit request.

## Risks / Trade-offs

Legacy comments can be lossy. Conservative refusal sacrifices coverage to protect human decisions. GitHub writes and local checkpoints cannot form a transaction, so ambiguous publication may require inspection. Coordination covers processes sharing the same local state root. Removing the command and mailbox consumer leaves normal discovery and human handoff available.
