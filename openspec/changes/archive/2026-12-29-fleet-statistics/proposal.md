# Proposal

## Why

The hub shows what factories do now. It does not show whether they get slower, more expensive or need more rework, and at which stage. Each repository dashboard shows sums for seven days, without a comparison with earlier periods or other repositories.

Two facts are lost today: `limits.json` and `state.json` keep only the last value. Past quota use and the reasons for free slots cannot be rebuilt later, so recording has to start before the page exists.

A manual analysis of 127 stored runs shows what such statistics find. More than half of the measured Claude coding and fix time went to `go test`, partly to repeated runs (#557). Agents used about 13% of the slot time, and the records do not fully explain the rest. Two pull requests that waited for hours caused most of the merge wait of 19 tasks.

## What Changes

- Record in each factory: slot time per day with the reason for free slots, observed use of provider limits, the time that agents spend in commands, limit pauses, and the size of a change split into code, tests, documentation and other files.
- Write one compact record per finished task, so that the hub does not rebuild tasks from run records.
- Add a Statistics page to the hub for the last 7 or 30 days: cost, delivery time, review rounds, first-round approvals, slot use, time by phase, change mix, repositories and providers. Medians, shares and averages are compared with the period before.
- Let the hub show elapsed and adjusted delivery time. Subtract only time spent waiting for a person during quiet hours.
- Show signals when a figure crosses a fixed threshold, with the numbers behind it.

## Capabilities

### New Capabilities

- `fleet-statistics`: figures, periods, comparisons, signals and the Statistics page of the hub.

### Modified Capabilities

- `run-telemetry-store`: daily records of slot time, limit use and agent usage, command time, change size, limit pauses and task records.

## Impact

The factory writes two more files per repository and optional fields in `run.json`. The hub reads the new files and still writes nothing. A new package computes the figures. Scheduling, delivery, prompts and the repository dashboard stay unchanged. No additional agent, model or GitHub call is made.

The first group of tasks is useful without the page and can ship in an earlier release.

Related work: #458 shows review figures in the repository dashboard and defines logical rounds. #539 records verdicts during `resume`. Until it is done, those verdicts stay unknown here. `cloud-publishing` does not publish statistics.
