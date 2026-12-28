---
name: release-development
description: Guide the maintainer through a dumb-factory release, starting with a full repository audit, code review and scope decision. Use only on explicit interactive request. Exclude automated issue, PR review and archive jobs.
---

# Release development

Use this skill interactively for `CroixANI/dumb-factory` when the maintainer explicitly requests it. Answer the maintainer in Russian. Write repository docs, issues, PRs and commit messages in English.

**Fresh invocation.** Complete phases 1–3, present the audit and stop for the scope decision. The audit allows read-only inspection, safe Git synchronization and local checks. Obtain separate permission for project edits and remote writes, and explicit execution permission before installing a binary, running paid agents, starting, stopping or restarting the factory, or requesting a PR resume. Treat `resume --pr <number>` as an execution request that can trigger local and GitHub writes even when a factory is already running.

**Continuation.** Use the [execution guide](references/execution.md) for the phase the maintainer authorizes. Refresh the relevant evidence and reuse approvals within their stated scope. A scope decision covers the plan PRs and, after their merge with the factory stopped, the milestone, issues and labels of that scope. It grants no permission to run anything. A merge notification alone grants no new permission.

## Who does what

The factory implements releases. This session prepares the work, watches it and verifies the result.

1. The maintainer starts this skill in a new session.
2. The session names the next release and explains in plain words what it will contain, why and how.
3. If the roadmap or the specifications need changes, the session puts them in separate PRs and the maintainer merges them.
4. The session checks whether the factory is stopped and otherwise asks the maintainer to stop it.
5. The session creates the milestone, the Feature and the Tasks, assigns all of them to the milestone, sets the labels and verifies the result.
6. The maintainer starts the factory. The factory works through the Tasks. The maintainer brings questions back to this session.
7. When the Tasks are done, the session follows the archive and the release to the end and verifies both.

| Who | Work |
| --- | --- |
| This session | Audit, scope proposal, OpenSpec and roadmap PRs, milestone, Feature and Task issues with `agent:ready`, readiness check before the start, diagnosis on request, verification of the archive and the published release |
| Factory | Code, tests, automated review and fixes for every Task, the OpenSpec archive PR, Feature and milestone closure |
| Maintainer | Scope decisions, merging every PR, starting and stopping the factory |

- Do not implement a planned Task in this session and do not offer it as an alternative. Work outside the factory is an exception that the maintainer requests, for example for a gap found during a release.
- Hand over the start command only after the issue graph is verified.
- Creating the milestone and assigning issues to it is the session's work. Follow [GitHub access](#github-access). The only exception is a session [without `gh`](#sessions-without-gh).
- Record agreed but deferred work in the roadmap or in the design of the change. After publication, remind the maintainer of it and discuss it before planning the next release.

Keep changes on dedicated branches and PRs. Never merge a PR, enable auto-merge, use `--admin`, force-push or bypass branch protection. Preserve local changes and active worktrees. Keep secrets out of commands, tool output and reports.

## GitHub access

Before the audit, run `gh auth status` as the whole tool call. Confirm the sign-in before relying on any other `gh` result.

- The host may run `gh` outside the agent sandbox only when every command in the call starts with `gh`. Inside the sandbox the keyring is hidden and `gh` reports an invalid token or HTTP 401 although the maintainer is signed in.
- Do not combine `gh` with `cd`, a leading variable assignment, a pipe, a loop or another program. Use `--repo`, `--jq` and explicit values. Pass issue and PR text with `--body-file`, because backticks in an argument also keep the call in the sandbox.
- Do not hide `gh` errors with `2>/dev/null`. Successful reads prove nothing about the sign-in, because this repository is public.
- After an authentication error, repeat the same operation as a separate `gh` call before drawing any conclusion. If that fails too, check how earlier sessions did it, then report the exact command and error.
- Never request a token, suggest a new sign-in or hand a step of this session to the maintainer because of an error from a combined call.

### Sessions without `gh`

Some hosts keep every command inside the sandbox, so `gh` fails even as a separate call. Codex in T3 Code is one of them. Confirm this with a single separate `gh auth status`, then use the session's GitHub tools. Do not look for another way to the credentials.

| Work | T3 Code tools |
| --- | --- |
| Create, edit, label, close, comment on and review PRs, switch between Draft and Ready | `pull_request_*` |
| Create issues with labels, comment, close and reopen | `create_issue`, `comment_on_issue`, `set_issue_state` |
| Edit the title, body or labels of an existing issue | Unavailable |
| Create a milestone or assign issues to it | Unavailable, the maintainer does it |

- Read releases, tags, milestones and workflow runs on the public GitHub pages if the session has web access. Otherwise list them in the report as not checked.
- If `git fetch` is blocked too, ask the maintainer to update the checkout and state which SHA you reviewed.
- Create the release graph in the order given in [the execution guide](references/execution.md#release-graph-without-gh).

## 1. Synchronize and establish release state

1. Read the applicable home and project `AGENTS.md` and `CLAUDE.md` files. Confirm repository identity, host, checkout, worktree ownership and exact SHA. Fetch origin and tags. When safe, fast-forward a clean local `main` with `git pull --ff-only`. Preserve dirty, divergent, occupied or factory-owned checkouts and inspect fetched `origin/main` with Git reads. State which SHA each check used and report any checkout limitation.
2. Read GitHub releases, tags and target SHAs, open PRs including Drafts, issues, release milestones and recent CI/release runs. Reconcile unfinished Features, Tasks and archive PRs. Count milestone issues separately from PRs and account for pagination. Use the session's GitHub read tools or `gh`, and report gaps in access. An unfinished release takes precedence over proposing another milestone.
3. Classify work as **published**, **merged without a release assignment**, **planned**, or **deferred**. Check publication and tag contents, compare main since the tag and consult the [roadmap](../../../docs/roadmap.md). On main, use `openspec/specs/` for the current requirements, active `openspec/changes/` for proposals and the archive for historical implementation evidence. Check each deferred brief's promotion criteria before proposing it for scope. Confirm assignments against the roadmap and published history. An archived change or a merged PR can still be unpublished.
4. Verify the actual runtime on the host if accessible. Identify the service manager, checkout, selected config, state root and log destination. On Linux with a user systemd unit, inspect its status and relevant journal entries. Read [setup](../../../docs/tool-setup.md) and [operations](../../../docs/operations.md) for defaults. Inspect only necessary, non-secret settings and sanitized diagnostics. Check Git, gh, Go, the linter and configured harness availability without running inference. Compare the installed binary and, where possible, the running executable (`/proc/<pid>/exe` on Linux) with main using `go version -m`. Record the Go version, CGO, VCS revision, dirty flag and any unknowns.

From the repository root, use an available OpenSpec CLI and a compatible Node runtime. Check the CLI's version and help. If it is available only in the local package cache, use that executable in place of `openspec`. Report a missing tool and seek separate approval before installing it.

```sh
OPENSPEC_TELEMETRY=0 openspec list --json
OPENSPEC_TELEMETRY=0 openspec list --specs --json
OPENSPEC_TELEMETRY=0 openspec validate --all --strict
```

## 2. Review the whole repository

Start with the [repository review map](references/audit.md) and [OpenSpec configuration](../../../openspec/config.yaml). Read the current implementation, tests, skills, docs, specs and automation. Use recent diffs and planned integration points to prioritize depth.

- Trace outcomes through cancellation, retries, uncertain writes, cleanup, restart, idle reconciliation and final batch reporting.
- Inspect shared state ownership, concurrency, Git identity and refs, worktree isolation, host subprocesses, harness sandboxing and the handling of untrusted data.
- Check issue claims, review and repair budgets, manual holds, lifecycle gates and external write readback. Trace telemetry durability separately from workflow checkpoints.
- Check CI and release triggers, required checks, artifact targets and missing verification. Keep a record of what you inspected and where evidence was unavailable.

### Checks

Run the current [AGENTS.md checks](../../../AGENTS.md) during the audit and before every PR. Verify the linter version against the repository and CI. Require empty gofmt output and use the normal CGO-capable environment for race tests.

```sh
gofmt -l .
golangci-lint run ./...
go vet ./...
go test -race ./...
go test -cover ./...
go build ./...
CGO_ENABLED=0 go build ./...
go list -m all
git diff --check
```

Record failures and coverage by package. Check staged changes with `git diff --cached --check` before committing. Revalidate OpenSpec after edits. Use the [CI target matrix](../../../.github/workflows/ci.yml) for platform-specific checks. Keep build artifacts outside tracked paths and preserve check settings.

## 3. Report and decide scope

Return a concise Russian report. Start with the release number, what it will contain, why and how, in plain words. Then add these sections.

1. **Status.** Latest publication and tag, main and reviewed SHA, merged work awaiting assignment, planned scope, installed and running binary, service state, PRs, issues, milestones, OpenSpec, local checks and CI. Link evidence and mark unavailable checks explicitly.
2. **Findings by severity.** Use stable IDs such as `P1-01`. P0 blocks release, P1 is high, P2 medium and P3 low. Include source, evidence, trigger, impact, fix, regression test, candidate release and effort S/M/L. Distinguish confirmed defects from hypotheses and note verified previous fixes.
3. **Recommendation.** Propose pre-release fixes, release scope, later work and any justified exclusions. Identify dependencies and decisions for the maintainer.

**Stop after the report on a fresh invocation.** Wait for the maintainer's scope decision before proceeding to phase 4.
