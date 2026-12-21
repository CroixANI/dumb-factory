---
name: swarm
description: Use swarm in T3 to split work across parallel agents with separate pull requests. Review each PR, test them together, and report which PRs need owner approval. For review alone, use review-pr.
---

# Swarm

Follow AGENTS.md. Never merge PRs, enable auto-merge, approve for the owner, or deploy manually.

## Plan the work

1. Read the request, specifications, code, tests, and fixtures.
2. Record the base SHA and shared contracts before you start. Include signatures, JSON/JSONL formats, error handling, and compatibility requirements.
3. Assign each file to one author. Include tests, documentation, and generated files.
4. Combine tasks that share files, require dependent contract changes, or require a specific merge order.
   Each PR must work alone and with the others. Use one PR if necessary.
5. If a contract changes, pause affected tasks. Update all affected instructions before you resume.

## Start the agents

Call `orchestrator_capabilities` once per thread before the first `delegate_task`.
Set `target.model` and `target.options` for each agent. Use the provider's supported settings.
Honor explicit user choices. Report unavailable choices. Do not switch providers without permission.

| Task | Model | Effort |
| --- | --- | --- |
| Mechanical edit | Fast | low |
| Routine code or review | Coding | medium |
| Concurrency, storage, complex defects, or integration review | Strong reasoning | high |

Prefer a different, equally capable model for review. Otherwise, use the same model with fresh context.

Each agent starts without parent history. Give each agent the repository, base SHA, goal, allowed paths, exclusions, contracts,
specifications, acceptance criteria, and exact check commands. Exclude secrets. Prohibit further delegation.
Include the reporting requirements below in the author brief.

Start all independent tasks with `delegate_task(role=implementation, isolation=worktree, mode=async)`.
Fill available slots before waiting. Start queued tasks as slots open.
Tell each author to stop before editing outside their scope. Require one non-draft PR per branch.
Only the parent can watch PRs.

After the final edit, require the author to repeat all checks and report these items privately.

- Changed files, cause, and fix
- Commands, results, test counts, and reasons for failures or skipped checks
- Contract and fixture changes, assumptions, and remaining risks
- Before the first independent review, up to four concrete edge cases that pose the highest risk in the changed behavior.
  For each, give the expected outcome and a regression test or verifiable code evidence. Tie the report to the PR head SHA.
  Consider cancellation between check and action, partial effects or a lost reply, stale SHA or hold state, and shutdown racing with admission when relevant.
  If no edge case applies, give a brief reason and mark this N/A.
- Final line in the format `PR <URL>, head <SHA>, checks and reviews <state>`

Follow each task's `next`. Process each result once as it arrives. Link each PR with `link_pull_request`.
Keep a private record per PR. Restore it from thread history when you resume.

- Author task IDs, childThreadId, model, effort, paths, branch, URL, and head SHA
- Author edge cases and fix evidence by head SHA
- Review task IDs, round count, reviewed SHAs, decisions, accepted SHA, and CI status

## Review each PR

Read all diff pages with `pull_request_read(include=["diff"])` and `cursor`.
Check the base, head, and file ownership. If paths overlap, pause affected authors until each file has one owner.

**Limit each PR to three rounds, including integration reviews and reviews after CI fixes.**
Count each successful review launch once per included PR. Ignore duplicate notifications.
Keep the count across commits. Never bypass the limit with a replacement PR.

Before launching any review, including integration, require private author evidence or a justified N/A for each PR's exact current head SHA.
A head change invalidates prior evidence and any N/A until the author refreshes or explicitly reconfirms it for the new SHA.

If the report is missing, stale, or invalid, send one supplemental request per PR per pending review via `t3_thread_send` to the original author's `childThreadId`.
Keep that limit across head changes. Make the evidence task read-only and prohibit edits and pushes. Route discovered fixes separately through the author fix rules below.
Record the task ID and follow its `next`. If sending or the evidence task fails, block the review and report the request failure.
Evidence requests and author checks consume no review rounds.

Re-read the base and heads before assessing each evidence reply and again immediately before launch.
If they differ from the SHAs used for the diff or tested combined tree, hold the launch. Repeat affected diff and ownership checks, clear stale acceptance and CI results, and rebuild and retest any stale combined tree.
Validate the report for the current head, even if the request named a superseded SHA.
If the current report is still missing or invalid after the supplemental task completes, block the review and report the evidence gap.

1. Start a fresh `delegate_task(role=review, isolation=shared, mode=async)` for each review.
   Review each PR separately first. For multiple PRs, reserve the last available round for integration.
2. Give the reviewer the PR URL, exact SHAs, previous findings, objections, and private author evidence or justified N/A for the reviewed head.
   Require a read-only review that verifies the author's cases, evidence, any N/A rationale, and each fix.
   Require independent scrutiny of the full diff, including behavior beyond the author's cases.
   Prohibit branch changes and published comments.
3. Require the same scrutiny for tests and production code. Ask which regression makes each test fail.
   Check weaker assertions, wider tolerances, skipped tests, changed baselines, and misleading mocks.
   For concurrent code, check cancellation, event order, and goroutine shutdown.
4. Require the reviewed SHA and verdict. For each finding, request the location, scenario, impact, and verification steps.
5. Verify each finding. Record why you dismiss any finding.
   Accept only a complete review of the current SHA with no confirmed defects, unmet requirements, or material test gaps.
6. Before requesting changes, check the remaining rounds. If none remain, stop and report the blocker.
   Send confirmed findings and required checks to the original author's `childThreadId` with `t3_thread_send`.
   Require the author to follow the fix instructions below and update the same branch and PR. Record the new task ID.
7. On a new head, clear acceptance and CI results. Repeat the review.
   If only the reserved round remains, review the corrected PR in full during integration.
   If the third review fails, stop automatic fixes. Report the blocker.

For each confirmed fix, require the author to check analogous sites, alternate paths, partial completion and cancellation, and regressions the fix could introduce.
Have the author route out-of-scope work to the coordinator.
Require a private report of the checks and test or verifiable code evidence for the updated head SHA.
Refresh affected edge cases and explicitly reconfirm any reused evidence for that SHA.

## Test multiple PRs together

Skip this section for one PR. Otherwise, wait for each PR to pass individual review or enter its reserved round.
Record the current base SHA and every PR head SHA. Never omit a blocked PR.
Apply the author fix checks to every edit prompted by integration, including merge conflicts, combined test failures, and integration review findings.

1. Check that every PR has a round left. Otherwise, block the set.
2. As coordinator, use `mktemp -d` for a temporary directory.
   Run `git worktree add -b <unique-branch> <directory>/combined <base-sha>` for local tests only.
   Never use this checkout for a child agent. Never push the temporary branch.
3. In PR number order, run `git merge --no-ff --no-edit <head-sha>` in the temporary worktree.
   On conflict, abort the merge. Return conflicts to the responsible authors before you retry.
   Run all repository checks and cross-component tests on the combined tree. Return failures to the authors. Rebuild after fixes. Builds consume no review rounds.
4. After the checks pass, apply all rules in **Review each PR**, including the evidence and SHA checks, and launch one fresh read-only reviewer.
   Supply the SHA list, local merge commit, test results, open questions, and private author evidence or justified N/A for each PR head.
   Use `git diff` and `git show` on those commits without switching branches.
   Check producer and consumer compatibility, event order, error handling, and tests across components.
   Require the reviewer to verify author evidence and fixes and independently review the full diff where required, including for corrected PRs.
   Require a verdict per PR and one for the set.
   Count this task once per PR, even when it includes a full individual review.
5. Accept the exact SHA list only after all checks pass and all blocking findings are resolved.
   Any base or head change invalidates this result.
   After integration review, check every PR's budget before requesting fixes, including CI fixes.
   If any budget is exhausted, block the set before edits. Otherwise, rebuild and repeat the combined review after fixes.
6. On every exit, wait until readers finish. Remove only your temporary worktree and branch.
   Stop cleanup if you find unexpected changes.

## Check CI/CD and report

After acceptance, use `t3_thread_send` to return each PR to its author.
Require CI/CD verification for the accepted SHA and failure analysis with `ci_logs`.
Retry a clear transient failure once per check and SHA. Route code fixes through the same author checks and independent review rules.
Treat missing results as unknown. Report persistent external failures or unavailable checks as blockers.

For pending checks, the author returns control. Process other available results first.
Then call `watch_pull_request(until=checks)` as parent and end the turn.
On wake, check all open PRs. Do not poll or duplicate active watches.

Before handoff, verify the entire accepted SHA list. Withhold the set during integration fixes.
Use `pull_request_read(include=["checks","threads"])` to confirm each PR is open, ready, conflict-free, and still needs owner approval.
Require the accepted head, successful pre-merge checks, and no unresolved blocking comments.
Call `unwatch_pull_request` for each watch you started before handoff.

Reply in the user's language. Show only ready PRs, one per line, with the total review count.
Use the format `[#123](URL) — 2 review rounds`.
If none qualify, say that no PRs await approval.
Report blockers separately only if the user must decide. Omit plans, logs, and intermediate verdicts.
