# Design

## Context

Writer.rebuildRuns aggregates by RunID and limits finished runs before rendering. Step.Attempt is local to a run. The Ready watcher released in 0.0.9 can release a slot while the same work continues. ACP already records CachedReadTokens, CachedWriteTokens and ThoughtTokens on attempts.

## Goals / Non-Goals

Deliver consistent task outcomes, timing and measured usage, then present them with Factory Panel in the same release. Keep scheduler behavior, pricing estimates, tool tracing and cross-provider quality comparisons outside this change.

## Decisions

- Persist a cycle ID, ordered run sequence, state revision and stable occurrence ID through the single writer. Reuse an open cycle for recovery, including interrupted and escalated work. New work includes a fresh archive run for verified remaining changes after a merge, even when the milestone never reopened. Otherwise require explicit new work or verified reopening. Successful cycles stay closed on replay. A real repeated execution still contributes usage.
- Resolve archive work by repository and persisted cycle, then unique PR binding or open milestone cycle. Record milestone number on PR reuse and resolve repairs from the bound PR or exact archive branch. Update sorted change names after quota revalidation without changing identity. Missing lists never clear known membership. Different canonical PR URLs identify distinct archive deliveries even on a reused branch. For legacy data match the PR first and use branch or title only when unambiguous. Never bind a new run to a closed cycle solely by branch. Isolate conflicting evidence.
- Store typed delivery evidence independently of run status. Join verified merge or revalidated no-work evidence to the cycle through the writer, including after a run ends. Foreground Ready and successful repair leave open work waiting. Apply the same rules to legacy records using structured evidence or verified GitHub state. Leave unsupported conclusions unknown.
- At startup and on throttled background refresh, reconcile unresolved cycles with a bound PR through read-only gh queries by repository and PR number. Include waiting and interrupted cycles even when the issue is closed or no watcher exists. Check merged_at before closed_at. Submit timestamped evidence to the writer only for the matching cycle and current PR. A verified merge takes precedence over archive no-work inference. Leave open, inaccessible or ambiguous records unchanged. Never change historical execution results, launch work or block scheduling.
- Use blueprint, stage and logical invocation within a cycle. Keep the same occurrence through retries, distinguish review and fix rounds and assign a new occurrence on intentional re-entry. Identify each execution independently of session, slot and provider. A resumed turn updating the same execution replaces its counters.
- Reduce canonical run summaries in Go before slicing history. Order states by sequence and revision, with deterministic ID ties. Move a cycle's single daily outcome to its latest effective UTC date while leaving usage on execution dates. Keep existing Runs and Recent fields and add task, step and grouped history projections to immutable snapshots. Sort finished groups by latest effective update then cycle ID. Preserve active and waiting projections.
- Carry the issue or archive cycle across publication. Associate pre-publication work only where a unique link is known. Keep ambiguous spending unattributed. Record waiting intervals from Ready until repair, merge or closure. Union overlapping intervals within each category. Report elapsed cycle time separately from summed worker time. Preserve open intervals at snapshot time. Use codes for preparation, worker failure, quota, review feedback, conflict, interruption, manual retry and unknown. Distinguish planned review rounds from retries.
- Fetch paginated PR reviews outside rendering. Share a per-repository cache and rate budget with PR reconciliation, coalesce requests per PR, refresh at most once per minute per PR and respect GitHub retry delays. Keep the last complete observation on partial reads. Keep the earliest submitted_at for a confirmed human submission per PR and commit_id, excluding pending reviews, bots and known automated identities, including factory submissions under a user account. Require a case-insensitive match in an optional repository-scoped human-only login allowlist (empty by default). Exclude shared or known automation accounts even on a match. GitHub account type alone is insufficient. Leave missing or uncertain evidence unknown. Never retain review text.
- Normalize supported metrics at adapter boundaries. Map ACP thought counts to reasoning. Keep reported totals separate from subsets, avoid adding parent and child usage and ignore context occupancy. Use existing worker eligibility per metric and exclude host waits. Reuse existing daily, provider, role and model dimensions. Expose safe summaries through the existing embedded templates with stable expansion keys.

- Collect paginated Releases and publication workflow metadata through read-only gh queries outside the render path. Cache observations via the existing writer, throttle refreshes and respect rate limits. Keep collection independent of scheduling and publication. Track source coverage separately, including missing permissions and expired attempt history.
- Add run-name to .github/workflows/release.yml before any job runs. Use the prefix "Release | " followed by the milestone title for milestone events or the exact tag for push events. For this workflow parse display_title using the same first-token rule as prepare for milestones and validate the full tag against release syntax. Use verified tag refs where available. Treat legacy generic titles as unassigned absent independent evidence. Keep publication triggers and permissions unchanged. Never infer a version from a shared commit, time proximity or workflow name alone. Keep ambiguous attempts unassigned. Sort distinct runs by start time with stable ID ties and reruns by attempt number and actual attempt start. Use publication time to identify recovery. Store safe identifiers, timestamps, conclusions and links only.

### Built-in progress in 0.0.10

Define fixed sequences in Go and reuse the same projection on cards and task pages. Keep RunSummary.Stage compatible as the current or terminal state. Reduce ordered stage events and execution summaries for history. A later stage alone cannot prove every preceding stage succeeded.

| Workflow | Display order | Re-entry |
| --- | --- | --- |
| Issue | Prepare → Code → PR → Review → Ready → Merge | Keep Review active during requested fixes. Count coding passes on Code. |
| Archive | Prepare → Archive → PR → Merge | Show Archive (2) on the first distinct conflict repair and reset Merge to pending. |
| Resumed work | Relevant portion of the original cycle | Preserve previous observations and resume at the actual stage. |

Keep each occupied slot rail on one line below the progress message, including Merge. Never add a Fix branch or wrap the rail on narrow cards. Reveal the active stage on initial display and stage changes. Preserve manual horizontal scroll on other updates. Preserve the actual Fix and conflict repair steps on the task page.

Count the first implementation and each distinct review fix or conflict repair from its start. Retries and resume within the same occurrence do not increment the count. The check on Code records the completed initial implementation. The activity message identifies ongoing repairs. Increment Review only when a new logical review round starts. Hide both counters at one.

```text
✓ Prepare ━━━ ● Code     ━━━ ○ PR ━━━ ○ Review    ━━━ ○ Ready ━━━ ○ Merge
✓ Prepare ━━━ ✓ Code (2) ━━━ ✓ PR ━━━ ● Review    ━━━ ○ Ready ━━━ ○ Merge
✓ Prepare ━━━ ✓ Code (2) ━━━ ✓ PR ━━━ ● Review ×2 ━━━ ○ Ready ━━━ ○ Merge
✓ Prepare ━━━ ✓ Code     ━━━ ✓ PR ━━━ ✓ Review    ━━━ ✓ Ready ━━━ ● Merge
```

These examples show initial coding, a requested fix, the second review and a separate first-pass merge wait. Preserve counters through merge monitoring for cycles with repeated work.

Map preparing_worktree, coding, publishing_pr, reviewing, archiving and waiting_merge to their matching labels. Keep requested fixes on Review. For an archive conflict activate Archive, count the original archive and each distinct repair once, omit the first count and keep Merge pending until monitoring resumes. For issue post-Ready conflict repair activate Code and reset Ready and Merge to pending. Invalidate prior approval and CI evidence for the new head and advance the review count when fresh review starts. Retain the repair type in activity. Use confirmed Ready evidence, including reconciliation, and show merge monitoring separately after slot release. Hide disabled review. Plan requires an observed planning stage. Show observed CI per head as supplemental status, without imposing a CI gate or inferring a fixed order. Only display review-only workflows when supported. Treat failed, escalated and completed as outcomes. Show the last observed stage alongside them. Leave gaps in old histories unknown. Use blueprint-defined graphs in 0.1.0.

### Active and historical details

Publish the active execution from startStep and finalize it through finishStep. Count distinct started logical occurrences separately from physical executions. Project safe round summaries from review records before they advance. Keep finding counts, affected file counts and links without comment bodies. Distinguish a changes-requested verdict from execution failure. Keep the active worker separate from the last completed provider.

Use a cycle fragment in the embedded HTML so a saved report can navigate without a server. Retain active, waiting and recent task details in the same snapshot. Preserve the selected cycle, focus, scroll, sorting, filters and expansion during refresh and return navigation. Keep the last good view on disconnect. Freeze offline times at observation. Use the same task outcomes for the summary, status distribution and history filters, with physical runs secondary. Keep usage tabs by provider, provider and model, and role.

Show task history and release outcomes as separate pages addressed by a view fragment in the same document, like task pages. Separate files or server routes would break the single self-contained report and need a second refresh path. Keep the history page number, filter and sort order in the fragment so reload and back restore them. Render every retained row and paginate in the client, 10 tasks per page, after filtering and sorting.

Use bounded pause codes for quota, rate limit, authentication and unknown causes. Associate waits with current cycles and slots. A configured provider without a known state remains unknown. Derive live elapsed time from timestamps in the client. A successful poll updates last check locally without rewriting the report.

### Factory Panel redesign

Treat `docs/design` as the visual reference and the progress-dashboard delta as the acceptance criteria. Move the tokens and component classes into embedded assets next to `internal/dashboard`, without comments, and use one named template per block. Choose status styles with classes and pass external content only as data. Do not add inline colours or `template.HTML`.

`docs/design` has no component for the stage rail, waiting PRs, the task page, review rounds, the execution timeline or release outcomes. For these blocks the progress-dashboard delta and the rail diagrams above are the only reference. Compose them from the existing tokens and components, and add each new component to `docs/design/components.html` in the task that introduces it. The external prototype linked from the design README is not normative.

Coder tasks verify presentation with Go tests of rendered markup, classes, `data-*` attributes, embedded CSS rules such as theme selectors, breakpoints and overflow containers, and the script hooks that save and restore view state. They add no browser harness and claim no visual verification. The maintainer checks rendering, narrow screens and live behaviour in a browser in a separate manual issue that keeps the milestone open until then.

Follow `prefers-color-scheme` for the theme and honor an explicit `data-theme` attribute. A header button switches between light and dark and keeps the choice in browser storage; without a stored choice the system theme applies. The maintainer asked for the switch during acceptance. Add no trend charts in this release. Keep the current polling contract: compare versions from `/api/status`, replace only the main content and restore view state around the swap. Use system fonts.

The redesign tasks share the templates, styles and client script, so they run one after another.

## Risks / Trade-offs

Legacy records may conflate reopenings. Mark inferred groups, order runs by start time then RunID and use the latest summary per run. Group legacy steps only with reliable occurrence evidence. Avoid inferring time or causes from free text. Bound history by group and keep attempt details compact to limit HTML growth.

## Migration Plan

Keep run.json SchemaVersion at 1 and add optional fields only. Test old-reader acceptance because higher versions are rejected. Older writers may discard new fields on rewrite. Rebuild projections from valid summaries without rewriting old files. On upgrade, persist the inferred link for a continued cycle. Preserve raw run views for compatibility and rollback. Validate offline and live parity before the redesign. The redesign changes rendering only, so rolling it back leaves records and the status API intact.
