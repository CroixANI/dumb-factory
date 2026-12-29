# Design

## Context

The factory closes an eligible Feature when its children close. The milestone reconciler owns automatic archive discovery and release closure. The archive edit session, provider invocation and commit-based comparison already support reusable parts of the new workflow.

## Goals / Non-Goals

Implement `dumb-factory archive --feature <number>` as a foreground command. It operates on one completed Feature. Keep automatic discovery and release actions in their existing workflows.

## Decisions

### Resolve the archive request

Acquire the normal repository lock for the command lifetime. If a factory owns it, report the contention before fetching or launching a coder. Verify that the configured repository matches the checkout, then fetch the Feature and complete child evidence. Require `type:feature`, a completed close reason, no assigned milestone, at least one child and confirmed closure of every child. Reuse the native sub-issue and textual task rules from Feature closure, including foreign child checks and the existing narrow fallback when native sub-issues are unsupported. Refuse incomplete or contradictory evidence.

Discover changes from explicit OpenSpec references in the Feature body. Resolve their presence at a pinned main revision using the existing change discovery rules. A Feature without references is an eligibility error. An absent, unknown, duplicate or not-planned Feature close reason is also an eligibility error. Refuse selected changes referenced by an open release milestone or one of its Features. Use complete bounded milestone and issue evidence for this check, including a recheck before publication. Report no work when all changes are confirmed absent and no unresolved archive PR exists.

### Authorize the closed Feature request

The command invocation authorizes one archive attempt independently of the automatic milestone settings. Require confirmed visibility and authenticated write access in all repositories. For public and internal repositories require the maintainer to supply the complete active set with repeatable `--change <name>` flags. An omitted or mismatched set reports the resolved names before launch and requires a fresh command. An already verified open PR or confirmed no-work result needs no new launch grant. Show the selected names before launching the coder. Pass only the Feature number, validated change names and host-generated assignment metadata to the prompt, with no Feature title or body. Bind the grant to the exact closed Feature, its content and verified child evidence. Recheck before launch and publication. If the bound evidence changes, stop and require a new request. Only the archive role may consume the grant.

### Verify or publish one archive PR

Use a distinct branch derived from the Feature number under `spec/archive-feature-<N>` and the existing private worktree and verified host commit boundary. Look up PRs by exact repository, branch and base. Before push or creation, persist a record with the repository, Feature number, request fingerprint, branch and expected head. Bind the fingerprint to the Feature title, body, type, close status, absence of milestone, sorted child identities and closure evidence, and sorted referenced and selected changes. Store the pinned source revision separately so ordinary movement of main does not invalidate reuse. Reuse only with matching record, fingerprint and verified PR head. A missing record, mismatched fingerprint, changed head, unmerged closed PR or occupied branch with unknown provenance requires a handoff. Include the existing PR URL when available and perform no new write or coder launch. Check existing PRs before launching the coder and before publication. A verified merged PR and confirmed absence of the originally selected changes yields no work, including when current selection is empty.

Use the configured archive skill with a dedicated Feature prompt that supplies the Feature branch and archive date. Update the default skill to accept that assignment. Verify the host commit against its pinned base before publication. Allow edits only under the selected active directories, their exact dated archive destinations and the primary spec files identified by those changes' delta inventory. Derive the allowlist from the pinned input. Check deletions and additions separately and refuse all unrelated edits. Retain the host file handoff, sandbox and required project checks.

Publish without the automatic conflict repair callback. Stop and report quota or conflicts and preserve recoverable work through the existing edit retention path. Exclude Feature archive branches from automatic repair and idle PR write admission even when they have an agent label. Read-only merge reconciliation can still observe them. With `compare_archive_plans` enabled, compare fresh verified archive commits using the existing observation and record a Feature archive target separate from ordinary issue and milestone archive targets. Persist evidence for read-only merge reconciliation after the command exits.

Return the verified PR URL after publication or reuse. Report no work as success. Return a failure for authorization, evidence or publication errors. Leave PR merge to the owner.

## Risks / Trade-offs

An explicit local invocation and the repository lock give the command a narrow authority and avoid competing with dispatch. A repository that runs continuously needs a deliberate stop before using the command. A separate proposal can design automatic discovery and admission to the running factory.
