# Proposal

## Why

The statistics of the hub count only the work of factories. Maintainers also use Claude Code and Codex directly: to plan releases, write specifications, coordinate other agents and fix things by hand. These sessions use the same provider limits, but no figure shows them.

The harnesses already store the numbers in their local session logs. Nobody has to estimate them.

## What Changes

- Add a skill, `record-session`. The operator runs it at the end of a session. The agent chooses a category, such as planning or coding, and runs one command of the factory binary.
- Add the command `dumb-factory session record`. It reads the log of the session and stores tokens, reported cost and times by UTC day. It stores no conversation text.
- Add a section `Sessions outside factories` to the Statistics page of the hub, with totals by category and by model. They stay apart from the figures of factory work.
- Support Claude Code and Codex first.

## Capabilities

### New Capabilities

- `session-usage`: the skill, the command, the stored records and their section on the Statistics page.

### Modified Capabilities

None. `fleet-statistics` keeps its figures and their meaning.

## Impact

A new package reads session logs. The binary gets one command, and the user's state directory gets one small file per recorded session. The hub reads these files and still writes nothing. Factories, scheduling, delivery and prompts stay unchanged. The command makes no network or model call.

The change needs the Statistics page of [`fleet-statistics`](../fleet-statistics/proposal.md). It is planned for `release/0.0.13`.
