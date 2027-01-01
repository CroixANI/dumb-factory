# Design

## Context

See `proposal.md` for the motivation. The facts that the assessment needs already exist:

- The host measures changed lines by category for each published head (`internal/delivery/change_size.go`, `store.ChangeSize`).
- The store keeps every review round with its verdict and head (`store.ReviewRecord`).
- The wait for merge already reads the pull request at each `poll_interval`, knows the head that the factory published, recognizes its own branch updates and honors the hold labels.
- The configuration file lives outside the clone, so a coder cannot edit it.

The agents never merge. `AGENTS.md`, `openspec/config.yaml` and the blueprint rule "no graph can merge" stay as they are. The merge in this change is a host step in Go, outside any agent and any blueprint graph.

The `protect-main` ruleset of this repository requires one approving review from a code owner. The account that opens a pull request cannot approve it, so the factory cannot merge under that rule.

## Goals / Non-Goals

**Goals:**

- One deterministic assessment that a reader can reproduce from the pull request and the configuration.
- A `report` mode that shows what the factory would merge before it is allowed to merge.
- A refusal that always names its reason.

**Non-Goals:**

- Review by a second model, a judge, or a tier proposed by a model. These belong to the later adversarial review work.
- A limit on the number of changed files.
- Detection of reverts and automatic reverts. This change only records who merged.
- Another identity for the factory, such as a GitHub App or a second account.
- Assessment of archive pull requests.
- Changes to slot handling, hold labels and the existing statistics figures.

## Decisions

### Tiers from rules, not a score

The assessment is a list of rules. Each rule that applies gives a tier and a reason, and the result is the highest tier. A score would need confirmed defects to calibrate and would not tell the owner what to change. Anthropic, Vercel and the Grok approval agent publish tiers with path overrides, not calibrated numbers.

`medium` and `high` both wait for a human in this version. They differ in the reason and in the advice to split the issue. Keeping both gives the statistics page the data to move limits later.

### Size lowers the tier only outside protected paths

A change at or below `small_change_lines` is `low` anywhere except on protected paths. The alternative was to let a very small change be `low` on protected paths too. It was rejected: two lines in a workflow can remove a required check or expose a secret, and the checks that would catch this are the files being changed. Every published policy that was reviewed keeps CI files with a human regardless of size.

### Counted lines reuse the existing categories

The count is code plus tests plus other, added plus deleted. Documentation and test data are excluded, as in the planning rule of about 400 lines per task in `openspec/config.yaml`. The default for `large_change_lines` matches that rule. The default of 20 for `small_change_lines` is a starting value to adjust after a period in `report` mode.

### One collection of path facts

One Git read of the diff between the merge base and the head gives the paths, the old paths of renames, the file modes and the binary marker. The read runs with the same isolation as the line count: no external diff, no textconv, attributes from the assessed head. Pattern matching is a small function in Go, because `path.Match` has no `**`.

### The review result survives only host branch updates

A branch update that the factory requested merges the base branch and leaves the diff of the pull request unchanged. CI runs again on the new head. Every other new head means that an agent or a person pushed after the review, so the tier is `medium`. The alternative, a new review after every push, costs a review per repair and is left to the later review work.

### GitHub decides mergeability

The factory does not evaluate required checks itself. It reads the merge state that GitHub reports for the pull request and merges only when GitHub says that all branch rules are satisfied. The factory then runs `gh pr merge <number> --<method> --match-head-commit <head>`. GitHub rejects the command if the head moved. The factory never passes `--admin` or `--auto`.

### Readiness is a list of named requirements

Three requirements gate `merge` mode: a configured reviewer, at least one declared check in the `repository` block, and at least one required status check on the base branch. The factory reads the rules of the base branch through the same read that already decides branch updates. Classic branch protection is visible only to administrators, so an unreadable rule counts as unmet. A numbered readiness level was considered and rejected: a named requirement tells the owner what to fix.

### Assessment comment and record

The comment uses a template in `internal/delivery/comments`, and carries a marker with the head so that a restart does not post it twice. The store record is written by the single telemetry writer. The merge observer already confirms merges; it gains the merging party, taken from the merge that the factory itself sent and confirmed.

### Rollout in this repository

1. Install with `mode: "report"` and compare the assessments with the owner's own judgment for a period.
2. Adjust the limits and path lists.
3. The owner removes the required approval from `protect-main` and keeps the pull request rule, squash and the required `lint` and `test` checks.
4. Switch to `mode: "merge"`.

To roll back, set `mode` to `off` or `report` and restart. No stored data needs a change.

## Risks / Trade-offs

- [After step 3, GitHub enforces only the required checks] → The review, path and size rules live in the factory. Any session with the owner's `gh` token could merge a green pull request. The rule in `AGENTS.md` that agents never merge stays, and this setup is meant for a single maintainer.
- [One reviewer shares blind spots with the coder] → `low` needs a first-round approval, a small or safe-path change and no protected path. A second reviewer is later work.
- [A mass rename changes many paths and few lines] → Both paths of a rename are classified, so a protected path is still caught. A file count limit is not in this version.
- [A safe path that is too broad] → Protected paths win over safe paths, and the large limit still applies inside safe paths.
- [The reviewer approves a wrong small change] → The host checks and required CI run on the merged head. The record of factory merges allows a later count of reverts.
- [Classic branch protection without admin access] → The factory never reaches `merge` behavior there and says why. A ruleset needs only read access.

## Migration Plan

The block is optional and `off` by default, so an upgrade changes nothing. Records from earlier versions have no assessment and show as such.

## Open Questions

- Which release carries this work. The roadmap entry says to assign one when the change is written.
- Whether the defaults of 20 and 400 lines hold after the period in `report` mode.
