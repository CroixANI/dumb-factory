# Proposal

## Why

When a provider reaches its quota, the operator of a running factory can only wait or restart it with another configuration. A restart stops every slot. [#799](https://github.com/CroixANI/dumb-factory/issues/799) lets the operator change the coder or the reviewer while the factory runs. The operator decides when to switch and when to switch back.

## What Changes

- Add `dumb-factory switch <coder|reviewer>` to change the provider, binary, transport, model or effort of one role in one running factory. `--reset` restores the role from the last accepted file settings.
- Add `dumb-factory reload`. The running factory reads its own startup file again, applies the agent settings of both roles together and clears temporary changes.
- Add `dumb-factory agents` to list the running factories of this machine with all five effective settings of the coder and the reviewer.
- Select a factory by its GitHub repository with `--repo OWNER/REPO` from any directory. Factories with different startup files stay independent.
- Apply a change to the next attempt. A running attempt finishes with its original settings. Work that waits for a quota can continue at once with another available provider. Partial edits that the old or new transport cannot hand over safely stay for the operator.
- Allow one early attempt when the operator selects another model of a paused provider.
- Add `(temporary)` to the settings of each role that differs from the accepted file settings, in the existing dashboard row and in `agents`.

A temporary change lasts until a reset, a successful reload or a restart. No command writes a configuration file. There are no fallback agents and no automatic switch.

## Capabilities

### New Capabilities

- `live-agent-settings`: the settings of each role in a running factory, the local commands, factory selection, and the use of changed settings by new and waiting attempts.

### Modified Capabilities

- `harness-rate-limit-pause`: an operator's switch ends a wait for the former provider, and a model change permits one early attempt.
- `repo-onboarding-init`: an assignment with coder labels keeps its approved settings when the operator switches the coder.
- `progress-dashboard`: the agent row shows the effective settings and the `(temporary)` suffix.

## Impact

The configuration package, the CLI, the local request path, the scheduler, delivery, the pause coordinator and the dashboard change. The tasks deliver the work in order, see [tasks](tasks.md). Commands stay unavailable until the workers honor them.

`--once`, foreground `resume` and `archive` keep their behavior. No new dependency, network port or file format for the configuration is needed. [Codex App Server](../codex-app-server/proposal.md) is a separate change. Quota detection of headless Codex is tracked in [#798](https://github.com/CroixANI/dumb-factory/issues/798). This change has no release assignment.
