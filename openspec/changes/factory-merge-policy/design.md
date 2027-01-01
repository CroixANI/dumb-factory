# Design

## Context

See `proposal.md` for the motivation. The current system shapes the design in these ways:

- The host measures changed lines by category for each published head (`internal/delivery/change_size.go`). The categories serve statistics. Executable source under documentation and fixture folders counts as documentation or test data there, and the read ignores submodules, old rename paths and binary rows.
- The review record (`store.ReviewRecord`) is a recovery checkpoint. The factory retires and deletes it at Ready. A CI repair or a conflict repair starts a new review cycle whose rounds start at 1 again.
- Telemetry summaries pass through a bounded queue and can be lost.
- A worker that holds a slot watches its Ready pull request until merge, also after a restart. With `max_open_issue_prs` a background monitor takes over, and `issue-claim-tracking` limits its writes to branch updates. `resume` never merges (`pr-review-resume`).
- A recovered wait accepts the first head it reads from GitHub as the expected head.
- The configuration file may lie in the main checkout (`docs/operations.md`, "Command source"). A configured skill path may be any file in the repository.
- The agents never merge. `AGENTS.md` and `openspec/config.yaml` stay as they are.
- The `protect-main` ruleset of this repository requires one approving review from a code owner. The account that opens a pull request cannot approve it.

## Goals / Non-Goals

**Goals:**

- One deterministic assessment that a reader can reproduce from the pull request and the configuration.
- A merge only on complete, durable evidence. Missing evidence always means a human.
- A `report` mode that shows what the factory would merge before it is allowed to merge.
- A refusal that always names its reason.

**Non-Goals:**

- Review by a second model, a judge, or a tier proposed by a model. These belong to the later adversarial review work.
- A merge by the background monitor, by idle reconciliation, by `resume` or in a `--once` run.
- A merge of a head that differs from the single reviewed head, including a branch update by the factory.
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

The built-in list covers what is the same in every repository. Release automation, credential handling, dependency manifests and the policy code differ by repository, so `merge` mode requires a non-empty `protected_paths`. The initial list for this repository, to be reviewed by the maintainer during the `report` period:

- `go.mod`, `go.sum`, `.golangci.yml`, `.gitignore`, `openspec/config.yaml`
- `scripts/**`
- `internal/config/**`, `internal/hostcmd/**`, `internal/repocmd/**`, `internal/release/**`, `internal/github/**`, `internal/git/**`
- `internal/skills/**`, `internal/prompts/**`
- the packages and files that implement the merge policy, added by the tasks that create them

### Trusted configuration

`merge` mode requires the configuration file outside the main checkout and every worktree. A pull request can then change neither the policy nor the declared checks. The skill files that the configuration names are protected automatically, and `.agents/` and `.dumb-factory/` are built in.

### Delivery evidence is its own durable record

The factory writes one file per pull request next to the repository lock, with atomic replacement (`internal/atomicfile`), as `ci/pr-<number>.json` does today. The host appends to it when it creates the pull request, when it publishes or accepts a head, and when a review returns a verdict. The assessment and the merge attempts live in the same file. The merge requires that these writes succeeded. Telemetry receives a copy for the dashboard and the statistics and is never the source for a merge decision.

A recovered wait reads the head from this file, not from GitHub. A pull request without the file, or with a failed write, has no tier.

### Clean review facts mean one head and one approval

`low` requires exactly one head in the evidence and exactly one verdict, an approval of that head. This rule covers a fix round, a new review cycle after a repair, a branch update, a conflict repair and a push by a person, without a definition of a logical first round. A branch update by the factory changes the head and starts CI again, but no review and no host check covers the new head, so it is not clean. In a repository that requires up-to-date branches, a pull request therefore leaves `low` as soon as the base branch moves.

### Only the slot worker merges

The merge step runs in the wait for merge of a worker that holds a slot. `issue-claim-tracking` stays unchanged: the background monitor still writes only branch updates. `pr-review-resume` stays unchanged. With `max_open_issue_prs`, a pull request that is handed off waits for a human. The open `declarative-blueprints` change keeps its rule that no graph merges; when it ships, a graph with a human gate must exclude its pull request from this policy, and that change states how.

### Admission reads and the merge request

The factory reads fresh before every merge: the rules of the base branch with the list of required checks and the merge queue setting, and the pull request with its state, base, head, complete labels and merge state. Only the merge state `CLEAN` admits a merge. The cached rule read of the branch update is not used.

The merge is `PUT /repos/{owner}/{repo}/pulls/{number}/merge` with `sha` and `merge_method`, sent through `gh api`. GitHub completes it or rejects it. `gh pr merge` is not used, because it can enable auto-merge or enqueue the pull request when the branch requires a merge queue.

A label or a base change between the last read and the request cannot be excluded. The head is guarded by `sha`. The window is one request long, and the hold label still stops every later attempt. This residual race is documented in the operations guide.

### Attempts and attribution

The factory writes the intent to the evidence file before the request and the result after it. A 2xx response marks a factory merge. A rejection with a reason counts toward the limit of three. An uncertain result, such as a timeout, counts as neither: the next read decides, and a pull request found merged after an uncertain result has an unknown merging party.

### Assessment comment

The comment uses a template in `internal/delivery/comments` and carries a marker with the head and a fingerprint of the policy. A new assessment with another marker posts a new comment that names the earlier one as replaced. The factory does not edit earlier comments.

### Merge wait in telemetry and statistics

The interval in which the factory is the party to merge is recorded as factory merge wait and kept out of the human wait figures. See the deltas for `run-telemetry-store` and `fleet-statistics`.

### Rollout in this repository

1. Move the configuration file outside the repository if it is inside, and set `protected_paths`.
2. Install with `mode: "report"` and compare the assessments with the maintainer's own judgment for a period.
3. Adjust the limits and path lists.
4. The maintainer removes the required approval from `protect-main` and keeps the pull request rule, squash and the required `lint` and `test` checks.
5. Switch to `mode: "merge"`.

To roll back, set `mode` to `off` or `report` and restart. No stored data needs a change.

## Risks / Trade-offs

- [After step 4, GitHub enforces only the required checks] → The review, path and size rules live in the factory. Any session with the maintainer's `gh` token could merge a green pull request. The rule in `AGENTS.md` that agents never merge stays, and this setup is meant for a single maintainer.
- [One reviewer shares blind spots with the coder] → `low` needs one approval with no fix, a small or safe-path change and no protected path. A second reviewer is later work.
- [The owner list of protected paths is incomplete] → The factory cannot check its content. The `report` period and the required non-empty list reduce the risk but do not remove it.
- [A mass rename changes many paths and few lines] → A renamed or deleted file outside safe paths gives `medium`.
- [A safe path that is too broad] → Protected paths win over safe paths, and the large limit applies inside safe paths.
- [Required up-to-date branches or bounded Ready handoff] → Many pull requests leave `low` or the slot before the merge. The statistics by tier and merging party show how often.
- [A label or base change during the merge request] → See "Admission reads and the merge request".
- [Classic branch protection without admin access] → The factory never reaches `merge` behavior there and says why. A ruleset needs only read access.

## Migration Plan

The block is optional and `off` by default, so an upgrade changes nothing. Pull requests from before the mode left `off` have no delivery evidence and no tier.

## Open Questions

- Which release carries this work. The roadmap entry says to assign one when the change is written.
- Whether the defaults of 20 and 400 lines hold after the period in `report` mode.
