# Proposal

## Why

The hub shows what factories do now. It does not show whether they get slower, more expensive or need more rework, and at which stage. Each repository dashboard shows sums for seven days, without a comparison with earlier periods or other repositories.

Two facts are lost today: `limits.json` and `state.json` keep only the last value. Past quota use and the reasons for free slots cannot be rebuilt later, so recording has to start before the page exists.

A manual analysis of 127 stored runs shows what such statistics find. More than half of the measured Claude coding and fix time went to `go test`, partly to repeated runs (#557). Agents used about 13% of the slot time, and the records do not fully explain the rest. Two pull requests that waited for hours caused most of the merge wait of 19 tasks.

## What Changes

- Record history in each factory: provider limit readings, slot use with the reason for free slots, the time that agents spend in commands, and the size of a change split into code, tests, documentation and other files.
- Write one compact record per finished task, so that the hub does not rebuild tasks from run records.
- Add a Statistics page to the hub for the last 7 or 30 days, compared with the period before: cost, delivery time, first-round approvals, slot use, time by phase, repositories and providers.
- Show signals when an indicator crosses a fixed threshold, with the numbers behind it.

## Capabilities

### New Capabilities

- `fleet-statistics`: indicators, periods, comparisons, signals and the Statistics page of the hub.

### Modified Capabilities

- `run-telemetry-store`: histories of provider limits and slots, command time, change size and task records.

## Impact

The factory writes three more files per repository and optional fields in `run.json`. The hub reads the new files and still writes nothing. A new package computes the indicators. Scheduling, delivery, prompts and the repository dashboard stay unchanged. No additional agent, model or GitHub call is made.

The first group of tasks is useful without the page and can ship in an earlier release.

Related work: #458 shows review figures in the repository dashboard. #539 records review rounds during `resume`. Until it is done, those rounds stay unknown here.
