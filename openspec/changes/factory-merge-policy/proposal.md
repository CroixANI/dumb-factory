# Proposal

## Why

A human merges every factory pull request today, including a two-line fix that passed review and CI. The roadmap planned a calibrated Change Risk score before any automatic merge, but a single repository never produces enough confirmed defects to calibrate one. Published practice from 2026 uses a risk tier from deterministic facts, with path rules that no tier can override.

## What Changes

- Add an optional `merge_policy` block to the configuration. Without it the factory behaves as today.
- Assess each issue pull request in Go when a worker makes it Ready and assign a tier: `low`, `medium` or `high`. The inputs are the changed files, the changed lines and what the worker saw of the delivery. No model takes part in the assessment.
- Assign `low` only when one worker, in one process, created the pull request, published its single head, passed the declared checks on it and received a single review verdict, an approval, and the change is either small or confined to the owner's safe paths.
- Keep a human for every change to protected paths. The list has a built-in part that the owner cannot shorten and an owner part that `merge` mode requires.
- Assign `high` to a change above the large-change limit and tell the owner that the issue may need splitting.
- Add three modes. `off` is the default. `report` assesses and reports but never merges. `merge` also merges `low` pull requests when the repository meets the readiness requirements.
- Merge only from that worker while it waits in its slot, only the assessed head, only when GitHub reports the merge state `CLEAN`, with one direct request. After a restart, a Ready handoff, `resume` or `--once` a human merges. The factory never bypasses branch rules, enables GitHub auto-merge or uses a merge queue.
- Record each assessment and the merging party. Show them on the pull request, the dashboard and the statistics page, and keep the factory's merge wait out of the human wait figures.

The work ships in two stages: `report` mode first, and `merge` mode after a period of observation and a second review of its requirements. See `design.md`.

Review by several models with a judge, a tier proposed by a model, automatic reverts and identities other than the `gh` account are outside this change.

## Capabilities

### New Capabilities
- `merge-policy`: the assessment of a Ready pull request, the repository readiness requirements, the merge by the factory, and the record of both.

### Modified Capabilities
- `run-telemetry-store`: a merge wait records the intervals in which the factory was the party to merge.
- `fleet-statistics`: the page shows factory merge wait apart from human wait, and the merge signal counts only the human part of the final merge wait.

## Impact

- Configuration: a new optional `merge_policy` block and its validation.
- Delivery: an assessment at the Ready transition and a merge step in the wait for merge of the worker that made the pull request Ready. The background monitor, `resume` and the agents still never merge.
- GitHub access: fresh reads of required checks, the merge queue setting, labels and merge state, and a direct merge request.
- Store, dashboard and statistics: an assessment record, a factory merge wait and counts by tier and merging party.
- Documentation: the configuration reference, the operations guide, the repository setup guide, the token permissions, the statements that the factory never merges, and the roadmap entry for merging low-risk pull requests.
- GitHub: the `gh` account needs permission to merge. A ruleset that requires an approving review blocks the merge, because the account that opened the pull request cannot approve it.
