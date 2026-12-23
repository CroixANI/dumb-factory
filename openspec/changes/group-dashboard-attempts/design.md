# Design

## Context

Writer.rebuildRuns aggregates by RunID and limits finished runs before rendering. Step.Attempt is local to a run. The Ready watcher planned for 0.0.9 can release a slot while the same work continues. ACP already records CachedReadTokens, CachedWriteTokens and ThoughtTokens on attempts.

## Goals / Non-Goals

Deliver consistent task outcomes, timing and measured usage before Factory Panel. Keep scheduler behavior, pricing estimates, tool tracing and cross-provider quality comparisons outside this change.

## Decisions

- Persist a cycle ID, ordered run sequence, state revision and stable occurrence ID through the single writer. Reuse an open cycle for recovery, including interrupted and escalated work. Only explicit new work or a verified reopening starts another cycle for the same target. Successful cycles stay closed on replay. A real repeated execution still contributes usage.
- Use blueprint, stage and logical invocation within a cycle. Keep the same occurrence through retries, distinguish review and fix rounds and assign a new occurrence on intentional re-entry. Identify each execution independently of session, slot and provider. A resumed turn updating the same execution replaces its counters.
- Reduce canonical run summaries in Go before slicing history. Order states by sequence and revision, with deterministic ID ties. Move a cycle's single daily outcome to its latest effective UTC date while leaving usage on execution dates. Keep existing Runs and Recent fields and add task, step and grouped history projections to immutable snapshots. Sort finished groups by latest effective update then cycle ID. Preserve active and waiting projections.
- Carry the issue or archive cycle across publication. Associate pre-publication work only where a unique link is known. Keep ambiguous spending unattributed. Record waiting intervals from Ready until repair, merge or closure. Union overlapping intervals within each category. Report elapsed cycle time separately from summed worker time. Preserve open intervals at snapshot time. Use codes for preparation, worker failure, quota, review feedback, conflict, interruption, manual retry and unknown. Distinguish planned review rounds from retries.
- Normalize supported metrics at adapter boundaries. Map ACP thought counts to reasoning. Keep reported totals separate from subsets, avoid adding parent and child usage and ignore context occupancy. Use existing worker eligibility per metric and exclude host waits. Reuse existing daily, provider, role and model dimensions. Expose safe summaries through the existing embedded templates with stable expansion keys.

- Collect paginated Releases and publication workflow metadata through read-only gh queries outside the render path. Cache observations via the existing writer, throttle refreshes and respect rate limits. Keep collection independent of scheduling and publication. Track source coverage separately, including missing permissions and expired attempt history.
- Match only identified publication workflows with explicit tag evidence, such as a verified tag ref or structured milestone-to-tag mapping. Never infer a version from a shared commit, time proximity or workflow name alone. Keep ambiguous attempts unassigned. Sort distinct runs by start time with stable ID ties and reruns by attempt number and actual attempt start. Use publication time to identify recovery. Store safe identifiers, timestamps, conclusions and links only.

## Risks / Trade-offs

Legacy records may conflate reopenings. Mark inferred groups, order runs by start time then RunID and use the latest summary per run. Group legacy steps only with reliable occurrence evidence. Avoid inferring time or causes from free text. Bound history by group and keep attempt details compact to limit HTML growth.

## Migration Plan

Read versioned fields additively. Rebuild projections from valid summaries without rewriting old files. On upgrade, persist the inferred link for a continued cycle. Preserve raw run views for compatibility and rollback. Validate offline and live parity before the redesign.
