# Proposal

## Why

A human merges every factory pull request today, including a two-line fix that passed review and CI. The roadmap planned a calibrated Change Risk score before any automatic merge, but a single repository never produces enough confirmed defects to calibrate one. Published practice from 2026 uses a risk tier from deterministic facts, with path rules that no tier can override. The factory already records those facts.

## What Changes

- Add an optional `merge_policy` block to the configuration. Without it the factory behaves as today.
- Assess each Ready issue pull request in Go and assign a tier: `low`, `medium` or `high`. The inputs are the changed paths, the changed lines and the review history. No model takes part in the assessment.
- Assign `low` only when the first review round approved the change and the change is either small or confined to the owner's safe paths.
- Keep a human for every change to protected paths. The list has a built-in part that the owner cannot shorten and an owner part.
- Assign `high` to a change above the large-change limit and tell the owner that the issue may need splitting.
- Add three modes. `off` is the default. `report` assesses and reports but never merges. `merge` also merges `low` pull requests when the repository meets the readiness requirements.
- Merge only the assessed head, only when GitHub reports the pull request as mergeable under the branch rules, and never with `--admin` or GitHub auto-merge.
- Record each assessment and who merged each pull request. Show them on the pull request, the dashboard and the statistics page.

Review by several models with a judge, a tier proposed by a model, automatic reverts and identities other than the `gh` account are outside this change.

## Capabilities

### New Capabilities
- `merge-policy`: the assessment of a Ready pull request, the repository readiness requirements, the merge by the factory, and the record of both.

### Modified Capabilities
None.

## Impact

- Configuration: a new optional `merge_policy` block and its validation.
- Delivery: an assessment at the Ready transition and a merge step in the wait for merge. The agents still never merge.
- Store, dashboard and statistics: a new assessment record and the merging party.
- Documentation: the configuration reference, the operations guide, the repository setup guide and the roadmap entry for merging low-risk pull requests.
- GitHub: the `gh` account needs permission to merge. A ruleset that requires an approving review blocks the merge, because the account that opened the pull request cannot approve it.
