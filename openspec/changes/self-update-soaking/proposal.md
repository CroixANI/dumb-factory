# Proposal

## Why

Operators of long-running factories need to know when a compatible release is available. They decide when to install it and restart the factory, including on hosts running directly in a terminal.

## What Changes

- Embed the release version and expose it through `--version`.
- Check GitHub release metadata periodically when idle. Show the current version, available version and release link in both dashboard views and log availability for terminal users.
- Keep the same-major guard and optional stable release waiting period. Channel selection only determines which release to recommend.
- Provide a read-only `dumb-factory update --check`. Only an explicit `dumb-factory update` downloads assets, verifies SHA-256 and replaces the executable. The operator restarts manually.

## Capabilities

### New Capabilities
- `self-update-delivery`: dashboard release notifications and operator-initiated, checksum-verified installation.

### Modified Capabilities
None.

## Impact

The release workflow supplies the build version. Configuration, release selection, the CLI, dashboard snapshots and operator guides gain update support. The embedded dashboard stays read-only. No supervisor or additional runtime dependency is required.
