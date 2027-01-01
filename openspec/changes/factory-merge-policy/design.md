# Design

## Context

See `proposal.md` for the motivation. The current system shapes the design in these ways:

- The host measures changed lines by category for each published head (`internal/delivery/change_size.go`). The categories serve statistics. Executable source under documentation and fixture folders counts as documentation or test data there, and the read ignores submodules, old rename paths and binary rows.
- The review record (`store.ReviewRecord`) is a recovery checkpoint. The factory retires and deletes it at Ready. A CI repair or a conflict repair starts a new review cycle whose rounds start at 1 again.
- Telemetry summaries pass through a bounded queue and can be lost.
- A worker that holds a slot watches its Ready pull request until merge. With `max_open_issue_prs` a background monitor takes over, and `issue-claim-tracking` limits its writes to branch updates. `resume` never merges (`pr-review-resume`).
- After a restart a waiting pull request takes its slot again through its monitor (`internal/factory/ready_watchers.go`). No worker waits for it, and the monitor accepts the first head it reads from GitHub as the expected head.
- The configuration file may lie in the main checkout (`docs/operations.md`, "Command source"). A configured skill path may be any file in the repository.
- The agents never merge. `AGENTS.md` and `openspec/config.yaml` stay as they are.
- The `protect-main` ruleset of this repository requires one approving review from a code owner. The account that opens a pull request cannot approve it.

## Goals / Non-Goals

**Goals:**

- One deterministic assessment that a reader can reproduce from the pull request and the configuration.
- A merge only by the process that saw the whole delivery itself. Everything else means a human.
- A `report` mode that shows what the factory would merge before it is allowed to merge.
- A refusal that always names its reason.

**Non-Goals:**

- Review by a second model, a judge, or a tier proposed by a model. These belong to the later adversarial review work.
- A merge after a restart, by the background monitor, by idle reconciliation, by `resume` or in a `--once` run.
- A merge of a head that differs from the single reviewed head, including a branch update by the factory.
- Durable evidence that would let a later process decide a merge.
- A separate count of slot time that waits for a factory merge.
- A limit on the number of changed files.
- Detection of reverts and automatic reverts. This change only records who merged.
- Another identity for the factory, such as a GitHub App or a second account.
- Merge queues.
- Assessment of archive pull requests.

## Decisions

### Tiers from rules, not a score

The assessment is a list of rules. Each rule that applies gives a tier and a reason, and the result is the highest tier. A score would need confirmed defects to calibrate and would not tell the owner what to change. `medium` and `high` both wait for a human in this version. They differ in the reason and in the advice to split the issue.

### Size lowers the tier only outside protected paths

A change at or below `small_change_lines` can be `low` anywhere except on protected paths. Two lines in a workflow can remove a required check or expose a secret, and the checks that would catch this are the files being changed.

### The policy counts every changed line

The count is every added and deleted line of every changed file. The statistics categories are not used as exemptions, because a Go file under `docs/` or `testdata/` and an embedded Markdown skill are executable. A documentation change reaches `low` through `safe_paths`, not through the count. The test-removal rule uses the test category only to raise the tier.

### A separate inventory of changed files

One raw Git read of the diff between the merge base and the head gives, for every file, the status, both paths, both modes and the binary marker. Submodules are included. The read runs with the isolation of the line count: no external diff, no textconv, attributes from the assessed head. `internal/delivery/acp_assignment.go` already reads both modes in this way. Pattern matching is a small function in Go, because `path.Match` has no `**`.

### Owner protected paths are required

The built-in list covers what is the same in every repository. Release automation, credential handling, permission selection, dependency manifests and the policy code differ by repository, so `merge` mode requires a non-empty `protected_paths`. The initial list for this repository, to be reviewed by the maintainer during the `report` period:

- `go.mod`, `go.sum` once it exists, `.golangci.yml`, `.gitignore`, `openspec/config.yaml`
- `main.go`, `command_source.go` and the other Go files in the repository root that wire commands, release and configuration
- `scripts/**`
- `internal/config/**`, `internal/hostcmd/**`, `internal/repocmd/**`, `internal/release/**`, `internal/github/**`, `internal/git/**`
- `internal/runner/**`, which selects the reviewer permissions and the coder tool access
- `internal/skills/**`, `internal/prompts/**`
- the packages and files that implement the merge policy, added by the tasks that create them

### Trusted configuration

`merge` mode requires the configuration file outside the main checkout. A pull request can then change neither the policy nor the declared checks. The startup refusal for a configuration with commands inside a linked worktree stays as it is, and the readiness check runs only after ordinary startup validation.

The skill files that the factory would select are protected by their selecting path and by the file that this path resolves to. `internal/skills` resolves symbolic links when it reads a skill, so a skill under `.agents/skills/` can point at any file of the repository.

### The deciding facts stay in one process

A merge decision that survives a restart needs durable evidence of the heads, the verdicts, the passed host checks and a `resume` in between. A failed write cannot mark such evidence as incomplete, and a later process cannot tell a complete file from a stale one. This version therefore keeps the decision in memory: only the worker that created the pull request, published its single head, passed the declared checks on it and received its single approval may merge it, and only before the process ends.

The cost is small. A `low` pull request merges as soon as its required checks pass, which takes minutes. A restart, a bounded Ready handoff or a `resume` in that time leaves the pull request to a human, as today.

The existing rule that a worker waits for the merge in its slot is what the merge step attaches to. The monitor that takes a slot after a restart gains no merge.

### Delivery in one run means one head and one approval

`low` requires exactly one published head and exactly one verdict, an approval of that head, seen by the same worker, and the assessed head must be that head. This rule covers a fix round, a new review cycle, a branch update and a push by a person, without a definition of a logical first round.

Some repairs leave one head and one approval: a conflict repair or a check repair before the first publication, and a CI repair that ends without a commit. The worker therefore keeps a repair flag for the delivery. Any repair sets it, and a set flag means a human merges. In the same way, any other head that the worker sees on the pull request ends `low` for the rest of the run, also when the first head returns: the wait for merge only logs a foreign head today and would accept the first head again. A retry after a quota pause and a retried reviewer answer are not repairs; the accepted verdict counts once, as in the review loop today.

The publisher can report success after it found a matching pull request or a matching remote head that it did not create itself in this attempt. The worker carries this provenance, and an inferred creation or publication means a human merges. In a repository that requires up-to-date branches, a pull request leaves `low` as soon as the factory updates its branch.

### Existing specs stay unchanged

`issue-claim-tracking` still limits the background monitor to branch updates. `pr-review-resume` still never merges. The open `declarative-blueprints` change keeps its rule that no graph merges; when it ships, a graph with a human gate must exclude its pull request from this policy, and that change states how.

### Admission reads and the merge request

The worker reads fresh before every merge: the required status checks and the merge queue setting of the base branch, and the pull request with its state, base, head, complete labels and merge state. Only the merge state `CLEAN` admits a merge. `internal/github/pr_snapshot.go` already requests `mergeStateStatus`. The cached rule read of the branch update is not used.

Rulesets are readable with the documented token permissions. Classic branch protection needs Administration read access, which the documented permissions do not include, so a repository with classic protection counts as not ready unless the account has that access. The merge queue setting is read from the pull request's base branch in the same GraphQL read; a read that fails counts as unmet, not as "no queue". The tests cover a ruleset, classic protection and both together.

The assessment reads the diff from the merge base, so it says nothing about what the base branch did since. A clean merge can carry a small edit into a file that the base branch moved into a protected folder. When the base head differs from the assessed merge base, the worker therefore computes the merge result locally, as the conflict check in `internal/git/merge.go` already does, reads the changed files between the base head and that result, and applies the tier rules again. The snapshot of the pull request already holds the base head (`internal/github/pr_snapshot.go`). A merge only for an up-to-date branch was considered and rejected: with several slots most pull requests fall behind `main` as soon as the first one merges, and a branch update makes a second head.

The merge is `PUT /repos/{owner}/{repo}/pulls/{number}/merge` with `sha` and `merge_method`, sent through `gh api`. GitHub completes it or rejects it. `gh pr merge` is not used, because it can enable auto-merge or enqueue the pull request when the branch requires a merge queue.

A label change, a base change or a new commit on the base branch between the last read and the request cannot be excluded. The head is guarded by `sha`. The window is one request long, and the hold label still stops every later attempt. This residual race is documented in the operations guide.

### Attempts and attribution

A 2xx response marks a factory merge in telemetry. A rejection with a reason counts toward the limit of three for the head. After an uncertain result, such as a timeout, the worker sends no further request for that head: the next read decides, and a pull request found merged at the requested head has an unknown merging party. A merge of another head is a merge by another party. The worker records the uncertain request in telemetry. The outcome reconciliation after a restart (`internal/delivery/outcome_reconcile.go`) keeps a recorded factory merge, records an unknown party if telemetry holds an uncertain request for the merged head, and records another party otherwise.

### Assessment comment

The comment uses a template in `internal/delivery/comments`. Its wording is conditional, not a promise: the factory merges this head if the worker still waits in its slot, no hold label is present and GitHub reports the pull request as ready to merge. A restart or a handoff therefore needs no second comment, and the background monitor gains no write. The comment is the public record of the decision. The worker merges a head only if the posted comment for that head says that the factory merges. A head that was announced as human-only stays with a human, also when the repository becomes ready later.

### Merge wait in telemetry and statistics

The interval in which the factory is the party to merge is recorded as factory merge wait. It stays part of the delivery time and of the time after Ready, and it is kept out of the human wait and the merge signal. The merge, the comment and the wait interval use one decision: whether this worker may merge this head now.

Slot time that waits for a merge is stored as one hourly total and keeps including the factory part. A separate total is left for later, because the factory part is minutes per pull request.

### Delivery in two stages

Stage 1 ships `report` mode: the configuration block, the facts, the assessment, the comment, the record and the counts by tier. It merges nothing, and the configuration refuses `mode: "merge"` until stage 2. A mistake in the rules then costs a wrong comment, not a wrong merge.

Stage 2 ships `merge` mode: the admission reads, the readiness check, the merge, the merging party and the factory merge wait. It starts only after a period in `report` mode and a second review of its requirements with the figures of that period. If few pull requests reach `low`, the rules change before the merge is built.

### Rollout in this repository

1. Install stage 1 with `mode: "report"` and set `safe_paths` and `protected_paths`.
2. For at least two weeks, compare the assessments with the maintainer's own judgment and count the merged pull requests by tier.
3. Adjust the limits and path lists, and review the stage 2 requirements.
4. Install stage 2. Move the configuration file outside the main checkout if it is inside.
5. The maintainer removes the required approval from `protect-main` and keeps the pull request rule, squash and the required `lint` and `test` checks.
6. Switch to `mode: "merge"`.

To roll back, set `mode` to `off` or `report` and restart. No stored data needs a change.

## Risks / Trade-offs

- [After step 5, GitHub enforces only the required checks] → The review, path and size rules live in the factory. Any session with the maintainer's `gh` token could merge a green pull request. The rule in `AGENTS.md` that agents never merge stays, and this setup is meant for a single maintainer.
- [One reviewer shares blind spots with the coder] → `low` needs one approval with no fix, a small or safe-path change and no protected path. A second reviewer is later work.
- [The owner list of protected paths is incomplete] → The factory cannot check its content. The `report` period and the required non-empty list reduce the risk but do not remove it.
- [A mass rename changes many paths and few lines] → A renamed or deleted file outside safe paths gives `medium`.
- [A safe path that is too broad] → Protected paths win over safe paths, and the large limit applies inside safe paths.
- [A restart, a handoff or required up-to-date branches] → The pull request waits for a human. The statistics by tier and merging party show how often a `low` pull request was merged by a person.
- [A label or base change during the merge request] → See "Admission reads and the merge request".
- [Telemetry loses the record of a factory merge] → The statistics then show another party. The comment on the pull request and the GitHub merge record remain.
- [Classic branch protection without admin access] → The factory never reaches `merge` behavior there and says why. A ruleset needs only read access.

## Migration Plan

The block is optional and `off` by default, so an upgrade changes nothing. Pull requests that became Ready before the mode left `off` have no assessment.

## Open Questions

- Which release carries stage 2. Stage 1 is planned for 0.0.14. Stage 2 gets a release after the review that follows the `report` period.
- Whether the defaults of 20 and 400 lines hold after the period in `report` mode.
