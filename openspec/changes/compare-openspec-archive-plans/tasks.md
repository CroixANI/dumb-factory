# Tasks

Each task is one pull request. Add offline tests and run all checks in AGENTS.md.

## 1. Read and compare Git objects

- [x] 1.1 Add a bounded local Git object reader and expose the planner's shared work limits. Collect a snapshot from a pinned commit with complete inventories. Test absent versus unreadable data, case aliases, symlinks, Git modes, unusual names, moved refs, output bounds, cancellation and old Git without lazy-fetch flags.
- [ ] 1.2 Blocked by 1.1. Reuse the object reader to compare a plan with the complete raw diff from the verified base to its direct archive commit. Test exact agreement, no-work, missing and additional paths, content and mode differences, edits outside OpenSpec, wrong raw parent and bounded reads.

## 2. Integrate with archive delivery

- [x] 2.1 Preserve the final rendered assignment date and change list, the resume flag and the edit session's verified commit IDs. Test ordinary completion, a quota retry across midnight with a refreshed assignment, no remaining changes, PR reuse and missing commit evidence.
- [ ] 2.2 Blocked by 1.2 and 2.1. Wire the opt-in observation after publication verification and persist the bounded outcome in the archive run summary through the telemetry writer. Test JSON round trip and old summaries, disabled mode with zero reads, checkout head mismatch, supported match and mismatch, failure and cancellation outcomes, panic containment, diagnostic redaction and unchanged publication.
- [ ] 2.3 Blocked by 2.2. Document the setting, telemetry, limits and measurement scope, including mode differences and resumed attempts. Add an end-to-end fake-harness archive that checks one persisted outcome, one publication and existing post-merge milestone closure. Cover existing PR reuse without a comparison attempt.
