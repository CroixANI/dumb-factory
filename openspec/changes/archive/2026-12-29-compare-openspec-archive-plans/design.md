# Design

## Context

The completed `openspec-archive-planner` capability computes edits through `PlanArchive`. It accepts explicit directory inventories, file bytes and a date. The milestone reconciler selects changes and the archive coder receives them in the archive prompt. The host edit session holds the actual source and committed revisions. Those revisions can differ from a main ref read during milestone discovery.

## Goals / Non-Goals

This increment observes new milestone archives through a local opt-in. It measures exact agreement and explains exclusions. The existing coder and publication flow remain responsible for archive delivery.

## Decisions

### Tie comparison to the completed archive attempt

Add `compare_archive_plans` to local configuration, default false. It has an effect only inside the enabled automatic OpenSpec archive workflow. Leave archive selection, launch admission, checks, conflict recovery and milestone closure under existing policy.

Keep the exact date and sorted change selection from the same render that produced the successful prompt. When revalidation changes the selection after a quota pause, replace the comparison input along with the prompt. Carry those values with the edit session's verified base and committed heads and record whether a prior interrupted attempt left a retained checkout. Compare between publication verification and conflict repair. Require that the verified checkout head equals the edit session's committed head and that the raw commit object has exactly one parent matching the recorded base. Reused archive PRs and failed or interrupted attempts have no comparable commit. Report a skip when input identity is ambiguous. Keep resumed attempts identifiable in comparisons against the final assignment and in aggregate match rates.

### Read Git objects with bounded work

Read tree entries and raw blobs at pinned object IDs. Read complete immediate-child inventories for the planner's relevant directories and complete selected source trees. Distinguish proven absence from unreadable data. Preserve raw names and modes, including unsafe entries needed for diagnosis. Use NUL-delimited tree records, literal paths, local-only Git commands and no optional writes, replace objects or lazy network fetches. Disable transports for Git versions that do not honor the no-lazy-fetch setting. Avoid filesystem reads through the coder worktree.

Read pinned objects from the repository root outside the WorktreeManager lock. Use one cancellable deadline of at most 10 seconds. Pass it to Git reads and check it between planning and comparison stages. The pure planner runs synchronously under its existing work limits. Discard its result if the deadline expired while it ran. Apply the planner's work limits before allocating blob data. Bound metadata records, command output and comparisons too. Share limits with the planner so the two layers cannot silently diverge. Treat a read failure or bound exceeded as an explicit outcome.

### Compare and report one outcome

Verify the expected edit set against the complete recursive raw tree diff from base to archive commit with rename detection disabled. Compare paths, presence, Git modes and raw bytes. Include changes outside `openspec/` in the difference count. Count each differing path once and classify absent expected paths, unexpected paths, byte differences and mode differences. A path can contribute to both the byte and mode counts. Treat a planner no-work result as an empty edit list.

Persist one structured outcome in the archive run summary through the existing telemetry writer. Include the milestone number, verified source and archive SHA when known, resume flag, counts and bounded reason codes. Distinguish exact match, mismatch, unsupported input, invalid snapshot, comparison unavailable and skipped when the attempt cannot be bound. Copy only allowlisted diagnostic codes. Exclude file contents, issue text, commit messages, raw paths and diagnostic detail. Emit a summary line with the same classification. On cancellation or drain, skip or stop collection and record an unavailable outcome if the comparison point has been reached. Use the existing run finalization path. A narrow recover around the observation converts a panic to comparison unavailable without changing delivery. Persistence failure uses existing telemetry failure handling. Never add a new agent retry for comparison.

### Gate the next increment on evidence

Use recorded outcomes from representative real archives to choose a supported rollout scope. Keep unsupported, invalid, stale and incomplete attempts visible when reporting match rates. Distinguish a semantic edit by the coder from a byte mismatch in a supported plan.

A separate change will define plan application, isolated project verification and publication. It must bind checks and the commit to the verified plan, keep credentials outside the check environment, revalidate milestone and repository authority before writes, preserve existing PR reuse, and keep human merge authority. A fallback to the coder needs its usual approval and a clean, owned starting state.

## Risks / Trade-offs

Comparing the pre-repair commit gives the planner and coder a common base. A later repair can change the final merged tree. A checkout with `core.filemode=false` can lose an executable bit when moving a file. The report counts it as a mode difference. An opt-in observation may produce few samples because archives occur only at eligible milestone closures. Limits and exclusions keep overhead bounded and make missing evidence explicit.
