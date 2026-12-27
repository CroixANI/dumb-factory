# Proposal

## Why

An operator who runs factories for several repositories on one machine has to open one dashboard per repository, each on its own port. Every factory already writes its state under one shared directory, so a single read-only page can show all of them.

## What Changes

- Add `dumb-factory hub --ui <host:port>`, a separate read-only process that finds every repository in the state directory and serves one overview page. Factories run as before and do not know about the hub.
- Show for each repository its folder, factory state (`active`, `stopped`, `no signal`), slots, waiting PRs, today's runs and cost, and what needs attention.
- Show the provider limits once, in a block above the repositories.
- Open the dashboard of a repository through the hub address: the live dashboard while its factory serves one, otherwise the saved report.
- Add the factory's folder and a summary of the current UTC day to `state.json`.

## Capabilities

### New Capabilities

- `fleet-hub`: discovery of local factories, the overview page and access to each repository dashboard through one address.

### Modified Capabilities

- `run-telemetry-store`: `state.json` gains the folder and the summary of the current UTC day.

## Impact

New packages read the state directory and serve the hub. The command line gains a subcommand. `state.json` gains optional fields under the same schema version. The dashboard templates, `--ui` on a factory, scheduling and stored run records stay unchanged.

The in-flight change `dashboard-sections` reworks the dashboard. Implement this change after it is merged.
