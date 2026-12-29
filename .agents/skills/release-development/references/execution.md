# Continuing an approved release

Use the [audit and checks](../SKILL.md#checks) for current evidence. Refresh GitHub state, the approved scope, the relevant main revision and factory activity before continuing. Reconcile partially completed steps and reuse existing milestones, issues, branches and PRs. After an ambiguous network failure, check the remote result before retrying a write.

Confirm which project edits, GitHub writes and execution actions the maintainer authorized. Treat planning approval, write permission and execution permission as separate. Approval to run the factory covers only the expected automation effects within its approved scope. Obtain specific approval for operator writes, configuration or binary changes, and requests to resume individual PRs.

## 4. Prepare the approved scope

- Resolve outstanding design decisions with the maintainer. With permission to edit and publish, put approved pre-release fixes on separate branches and PRs. Wait for human merge before relying on them.
- Use the relevant OpenSpec skills to update or propose the agreed change. Reconcile proposal, design, delta specs, tasks and roadmap. Keep tasks independently reviewable and within the size limit in the `tasks` rules of `openspec/config.yaml`, identify dependencies and serialize edits to shared files where practical. Note likely parallel worktree conflicts.
- Run strict OpenSpec validation and the required checks before publishing a documentation PR. If the agreed change is already complete on main, verify it and skip redundant work.
- After human merge, fast-forward main safely and verify the actual change files and tasks on `origin/main`. Do not plan GitHub work from an unmerged draft.

## 5. Create the release graph for the approved scope

1. Confirm the approved release version, specifications on main and absence of another open release milestone. An unfinished previous release takes precedence. Check active factory processes and the configured issue filter **before** creating any issue.
2. Keep tasks undiscoverable until the whole graph is verified and execution is authorized. With an active `issue_label: "agent:ready"` filter, omit that label initially and check template defaults. Without a reliable gate, arrange an authorized idle stop before creating tasks. Never interrupt active workers. If the factory is already stopped, keep it stopped through planning.
3. Following [GitHub access](../SKILL.md#github-access), create or reuse one `release/X.Y.Z` milestone with `gh api -X POST repos/OWNER/REPO/milestones -f title=release/X.Y.Z -f description="..."` and a parent `type:feature` issue following the live templates. Include the OpenSpec change path, goals, scope and acceptance criteria.
4. Create atomic `type:task` issues in dependency order. Include the same milestone, Parent Feature, goal, context, scope, acceptance criteria, tests, mandatory checks and an OpenSpec Reference pointing to the exact change, requirements, design and task IDs. Write each actual dependency as a standalone `Blocked by #NNN` line using the real issue number. Leave the dependencies section empty for independent tasks.
5. Update the Feature's Child Tasks checklist with real links such as `- [ ] #123 Implement the parser`. Read back labels, milestone assignments and both directions of parent linkage. Check for missing tasks, cycles, self-dependencies and conflicting edits. Estimate the changed lines of code and tests for each Task against the size limit in the `tasks` rules of `openspec/config.yaml`. List every Task above the limit and split it, or record the maintainer's decision to keep it, before any Task becomes runnable. Provide a task table with the estimates, dependency graph, likely parallel waves and readiness state.
6. Apply `agent:ready` to the verified Tasks when safe. With a stopped factory this is part of creating the approved graph and needs no separate approval. Leave the Feature and maintainer acceptance tasks without the label. Editing the title or body of a labeled Task invalidates its approval, so remove and apply the label again after an edit. If applying it can trigger a running factory, wait for execution permission and complete phase 6 preflight first. An incomplete graph must never become runnable.

### Release graph without `gh`

Use this order only in a [session without `gh`](../SKILL.md#sessions-without-gh). Issues cannot be edited after creation there, so each one must be complete from the start. The approvals and checks above still apply.

1. Ask the maintainer to confirm that the factory is stopped and stays stopped until the graph is verified. Do not create issues while it runs.
2. Prepare the full text of the Feature and every Task. Check the dependency graph and the size estimates before the first write.
3. Create the Feature with `type:feature`. List the planned Tasks by title in its Child Tasks section. The Tasks refer to the Feature, so its checklist needs no issue numbers.
4. Create the Tasks in dependency order with `type:task` and `agent:ready`. Give each one `Part of #<Feature>` under Parent Feature and `Blocked by #NNN` lines with the real numbers of the Tasks created before it. Leave `agent:ready` off maintainer acceptance tasks.
5. Read every issue back. If one is wrong, give the maintainer the exact correction. An edited Task needs `agent:ready` removed and applied again. Alternatively, close it and create a replacement, together with every issue that refers to it.
6. Hand the milestone to the maintainer in one message: the title `release/X.Y.Z`, a description, the link `https://github.com/OWNER/REPO/milestones/new` and the numbers of the Feature and all Tasks. On the Issues page they can select these issues and set the milestone for all of them at once.
7. Verify the milestone and its issue count on GitHub, or ask the maintainer to confirm them if the session cannot read them. Hand over the start command only after that.

## 6. Run and monitor only with explicit execution permission

- Recheck main, active slots, service or process, worktrees, actual binary SHA, host tools and non-secret coder/reviewer configuration. Verify repository ownership and state root using the [Operations Reference](../../../../docs/operations.md#repository-ownership). Preserve an existing healthy instance when appropriate.
- Check the release end state before dispatch. For automatic OpenSpec archiving, verify both lifecycle settings, repository visibility, authenticated write access and support for milestone authorization in the installed revision. Confirm that the release references the intended changes. Plan the archive after the last task and Feature close. An open archive task in the same milestone blocks this transition. If automation is unavailable, record who will archive manually.
- If a rebuild is needed, build the verified clean main revision with `CGO_ENABLED=0 go build -trimpath` to a temporary location outside the checkout. Verify build metadata before any authorized replacement of the installed binary and recheck the running executable after an authorized restart.
- Use the actual service manager when available. Inspect the unit or launch configuration and log destination. Confirm the PID, repository, slots, harnesses and startup logs. For an already running gated instance, release the verified tasks only after preflight and with permission to apply the readiness labels. Never start a competing process.
- Let dumb-factory drive implementation and automatic review. Keep host networking and GitHub credentials outside offline agent sandboxes. Preserve configured harnesses on quota exhaustion. Do not silently take over task implementation, change providers or bypass policy.
- Monitor runtime logs for slot assignment, worktree setup, coder and review rounds, publication, CI, conflicts, timeouts, quota pauses and cleanup. Distinguish requested changes, technical failures and manual handoff. Report ready PR links, verified head, check state and actionable blockers. Redact raw agent output and secrets.
- After each reported merge, confirm what happened in GitHub and the service logs. Diagnose failures and propose fixes within the authorized scope. Report the last observed state if monitoring ends. Claim background monitoring only when it is actually active.

### Resume one interrupted review

Follow [Operations](../../../../docs/operations.md#resume-an-interrupted-review) and the [resume specification](../../../../openspec/specs/pr-review-resume/spec.md). Before an approved request, identify the repository, PR, current head, owner and holds. Confirm permission to execute this continuation and for the writes it can trigger, including mailbox or checkpoint writes and eligible GitHub effects. Use the existing configuration and let the owner perform its proof and admission checks.

Check the request ID and owner's outcome after scheduler admission. On an unconfirmed reply, inspect the owner log or telemetry before considering another request. In foreground mode, check the verified Ready outcome and cleanup. After a refusal, preserve manual holds and retained evidence. Report the specific blocker and leave any manual push, label removal, Ready transition or checkpoint cleanup to separately authorized handling.

## 7. Verify completion

1. Reconcile every Task closure with its merged PR and confirm Feature closure. Inspect the OpenSpec archive PR when applicable. Check the resulting specs, archived change and remaining active changes. Wait for human merge.
2. Confirm automated milestone closure and the expected release workflow for that revision. If lifecycle automation is disabled or failed, report the reason before intervening. Avoid manual closure or duplicate release triggers.
3. Verify publication, tag target (dereference annotated tags), workflow result, expected platform files and `SHA256SUMS.txt` against the release workflow. Download assets to a fresh temporary directory. Verify the manifest covers all expected binaries and compute each digest. Report any missing or unverified artifact.
4. Synchronize main safely and compare it with installed and running revisions. Report whether a rebuild is needed. Summarize delivered changes, issues, PRs, dogfooding problems, hotfixes, known limitations, debt, available metrics and the next roadmap item.
5. List the work deferred from this release with links and ask the maintainer what to do with it. Stop without starting another release.
