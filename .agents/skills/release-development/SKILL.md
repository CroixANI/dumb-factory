---
name: release-development
description: Guide the maintainer through a dumb-factory release, starting with a full repository audit, code review and scope decision. Use only on explicit interactive request. Exclude automated issue, PR review and archive jobs.
---

# Release development

Use this skill interactively for `CroixANI/dumb-factory`. Answer the maintainer in Russian. Write repository docs, issues, PRs and commit messages in English, following local conventions.

**New session:** complete phases 1–3 autonomously, report and stop for the release scope decision. A request to prepare the next release grants no permission to publish, edit project files, create branches, change configuration, install a binary, run paid agents or start, stop or restart the factory. Safe Git synchronization and local checks are part of the audit.

**Continuation:** when the maintainer explicitly requests a later phase, read [the execution guide](references/execution.md), refresh the relevant state and resume at the authorized step. Reuse earlier approvals within their scope. A merge notification alone does not authorize creating another milestone or launching a process.

Never merge a PR, enable auto-merge, use `--admin`, force-push, bypass branch protection or expose credentials. Keep work on dedicated branches and PRs. Never overwrite local changes or interfere with active factory worktrees.

## 1. Synchronize and establish release state

1. Read applicable home and project `AGENTS.md` and `CLAUDE.md` instructions. Confirm repository identity, checkout and host. Check `git status -sb`, branches, recent commits and `git worktree list`. Fetch origin and tags. When safe, switch to `main` and run `git pull --ff-only`. If dirty, divergent, in a factory worktree or blocked by another checkout, preserve it. Review the fetched revision with read-only Git commands where possible. Identify the exact SHA used for each check and report limitations.
2. Inspect GitHub releases, tags, commits since the last published release, open PRs including Drafts, issues, milestones and recent CI/release runs. Check parent Features, child Tasks and any archive PR left unfinished. Distinguish GitHub milestone PR counts from issue counts. Reconcile partial releases before proposing another. Keep one active release milestone at a time.
3. Inspect the actual runtime on the host. On the maintainer's setup, the project usually lives in `~/projects/dumb-factory` on `croixani@omarchy-server`. Use the current machine if already there. Check `systemctl --user status dumb-factory`, running processes, children, slots, worktrees and recent logs under `~/.local/state/dumb-factory/logs/`. Inspect only non-secret fields of `~/.config/dumb-factory/config.json` or the selected config. Check availability and versions of Git, gh, Go, the linter and configured harnesses without running inference.
4. Compare `go version -m ~/.local/bin/dumb-factory` with local and remote main. On Linux inspect the active process separately with `go version -m /proc/<PID>/exe` where available. Record Go version, CGO, VCS revision, dirty flag and whether a rebuild is warranted. Report missing evidence as unknown.
5. Read `README.md`, `docs/{architecture,roadmap,open-factory-spec,repo-setup,tool-setup}.md`, `openspec/config.yaml`, active changes, current specs and the previous archive. Inspect `.agents/skills/`, workflows and GitHub templates. Read the [historical architecture review](../../../docs/architecture-review.md) as context, then verify its findings against current code. Reconcile docs, shipped code and planned capabilities. Derive the next version from the roadmap and published history. Do not select an unassigned proposal just because it was edited recently.

Run from the repository root using the project OpenSpec CLI:

```sh
mise x node@26.15.0 -- npx --yes @fission-ai/openspec@latest list --json
mise x node@26.15.0 -- npx --yes @fission-ai/openspec@latest validate --all --strict
```

Check the proposed release's proposal, design, delta specs, tasks, dependencies, open decisions and readiness. Report any mismatch with previously agreed requirements.

## 2. Review the whole repository

Read the implementation, tests, skills, docs, specs and automation across the repository. Use recent diffs and upcoming integration points to prioritize depth. Track what you actually inspected and disclose gaps.

- **Correctness and recovery.** Trace errors, cancellation, exit codes, retries, backoff, timeout paths, idempotency, interruption, restart and cleanup. Check idle reconciliation and final batch logging against actual outcomes.
- **Concurrency.** Inspect shared state, channels, mutexes, goroutine and subprocess lifetimes, slot isolation, worktree ownership, Git metadata operations and process locks.
- **GitHub lifecycle.** Trace issue claims, dependencies, origin and ref verification, push visibility delays, stale heads, re-review, conflicts, closed PRs, feature closure, archival, milestone closure and release triggers.
- **Harnesses.** Compare Claude, Antigravity and Codex adapters. Check prompt and diff transport limits, structured results, sandbox boundaries, quota exhaustion, reviewer failures, requested fixes, human escalation and bounded loops. Preserve the configured provider.
- **Safety.** Follow untrusted issue, PR, model and path data through prompts, host commands, file access, URLs, logs and public comments. Check secret handling, temporary files and the separation between offline agents and network-capable host.
- **Architecture and diagnostics.** Check zero external dependencies, platform support, maintainability, tests, telemetry integrity, log ordering, severity and correlation by slot, issue, PR, milestone and round. Distinguish planned features from regressions.
- **CI and releases.** Inspect triggers, path filters, required checks, test gaps, flaky tests, artifact matrix, tags and checksums. Compare claims about platform support with actual builds.

### Checks

Run the current `AGENTS.md` checks during the audit and before every PR. Record failures separately. Require no paths from gofmt. Use the normal race-test environment and scope CGO disabling to release builds.

```sh
gofmt -l .
golangci-lint run ./...
go vet ./...
go test -race ./...
go build ./...
git diff --check
go list -m all
CGO_ENABLED=0 go build ./...
```

During the audit also run `go test -cover ./...` and report per-package coverage. Check staged changes with `git diff --cached --check` before committing. For platform-specific work cross-build the release workflow's targets. Revalidate OpenSpec after edits. Keep build artifacts outside tracked paths. Never weaken a check to obtain a pass.

## 3. Report and decide scope

Return a concise Russian report with these sections:

1. **Status table.** Latest publication and tag, main and reviewed SHA, installed and running binary, service state, PRs, issues, milestones, OpenSpec, dependencies, lint, vet, tests, race, coverage, builds, CI, next release and readiness. Link relevant records. Mark unavailable checks explicitly.
2. **Findings by severity.** Use stable IDs such as `P1-01`. P0 blocks release, P1 is high, P2 medium, P3 low. Keep optional improvements separate. For each give the source location, evidence, trigger or reproduction, impact, fix, regression test, target release and effort S/M/L. Separate confirmed defects from hypotheses. List verified previous fixes with their regression tests. Report a clean area honestly.
3. **Recommendation.** Group findings into pre-release hotfixes, proposed release scope, later releases, tracked debt and justified exclusions. Identify scope conflicts, suggest dependency order and raise only outstanding decisions with a recommendation and trade-offs.

**Stop here on a fresh invocation.** Wait for the maintainer's scope decision before editing anything. The remaining phases are in [references/execution.md](references/execution.md).
