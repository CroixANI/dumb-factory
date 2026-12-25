# How long do Ready PRs occupy worker slots?

A worker currently keeps its slot and checkout while a human decides when to merge. With two slots, two Ready PRs can stop new work even if another issue is independent. The [OpenSpec proposal](../openspec/changes/archive/2026-12-24-release-slots-for-ready-prs/proposal.md) describes an opt-in alternative.

## Observations

Local factory logs from December 16–18, 2026 contained 23 matched issue runs with automated approval and an observed merge. Two overlapping waits for issues #65 and #66 lasted 23.0 and 22.8 hours. Another wait for #98 lasted 4.8 hours. The three waits account for about 94% of all post-Ready slot time in this sample.

| Sample | Pick to Ready | Ready to observed merge | Total slot-hours | Ratio of total to pre-Ready time |
| --- | ---: | ---: | ---: | ---: |
| All 23 runs | 3.80 h | 53.70 h | 57.51 h | 15.12× |
| Other 20 runs | 3.30 h | 3.15 h | 6.45 h | 1.95× |

Totals use unrounded durations. Concurrent slots each contribute time. The median of the 23 individual ratios was 1.77×. Median pick-to-merge time was 16 min 22 s.

## Reproducing the calculation

1. Read timestamped factory log events in order. Reset the matching state at each process start. For each slot and issue, start a new attempt at the latest `picked issue`.
2. Keep attempts with `review approved; PR marked ready for review` followed by `PR merged`. Use the last such approval before the merge. Exclude failures, interrupted attempts and incomplete sequences. No transcript content is needed.
3. Subtract the pick time from the approval time and the approval time from the observed merge time. Sum each interval across attempts. Divide the sum of both intervals by the first sum. Repeat after excluding the three longest waits to show sensitivity.

This measures slot occupancy from dispatch. It excludes discovery, cleanup, retries outside matched attempts and time between jobs. The second interval includes polling latency and any later intervention. It cannot distinguish human delay from CI or other causes.

## What to measure in a trial

The 15.12× ratio assumes instant slot release, no extra repair cost and unlimited independent work. It describes how many slot-hours were tied up. It cannot predict merged PRs per day or how quickly one issue will merge. Blockers, provider quotas and a finite PR limit can absorb most of the apparent gain.

Compare the default and opt-in modes on similar queues with the same slots, model and review policy. Record Ready PRs and merges per elapsed hour, median and p95 pick-to-merge time, time at the cap, peak open PRs, repair attempts, GitHub reads and cost per merge. Separate periods with no eligible backlog. Stop the trial on duplicate work or unsafe repair. Revert to the default if the review queue grows without improving delivery.
