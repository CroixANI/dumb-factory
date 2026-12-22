# Tasks

Each task is one PR. Add focused Go tests using offline peers and run all AGENTS.md checks, go build ./... and strict OpenSpec validation. Keep the public configuration disabled until delivery supports the full path.

## 1. Runner foundations

- [x] 1.1 Extract bounded ACP session and turn lifetimes. Test handshake, idle behavior, timeout, cancellation, child exit and unchanged read-only review.
- [ ] 1.2 Bind the coder submit_result endpoint to one attempt. Test schema rejection, missing, duplicate, stale and late submissions independently of the transport.

## 2. Coder adapter

- [ ] 2.1 Implement the coder permission policy and effective settings checks. Test session mismatches, path and symlink escapes, Git metadata and command denial. Depends on 1.1.
- [ ] 2.2 Combine scoped edits and submission in the ACP coder adapter. Verify turn completion, host commit handoff, quota classification and sanitized attempt telemetry. Depends on 1.2 and 2.1.

## 3. Delivery and selection

- [ ] 3.1 Own the session in issue delivery. Test reuse after review readback, changed heads, reviewer isolation and cleanup on every exit before worktree release. Depends on 2.2.
- [ ] 3.2 Integrate fresh-session recovery with durable checkpoints and provider pauses. Test interrupted fixes, uncertain writes, manual holds and budget preservation across restart. Depends on 3.1.
- [ ] 3.3 Enable Antigravity coder transport selection and wire issue and resume paths. Test legacy and invalid configurations, independent reviewer transports and unchanged archive invocation. Depends on 3.2.

## 4. Qualification and documentation

- [ ] 4.1 Exercise the CLI offline with fake ACP and headless peers, a local Git remote and fake GitHub. Verify same-session fixes, isolated review, restart, cancellation and no duplicate publication. Depends on 3.3.
- [ ] 4.2 Document configuration, permission limits, recovery, rollback and a disposable live qualification procedure. Reconcile architecture diagrams, agent runtime, README, setup and operations with tested behavior. Check examples and links. Depends on 4.1.
