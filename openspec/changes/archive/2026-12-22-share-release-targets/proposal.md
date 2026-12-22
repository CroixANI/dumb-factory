## Why

CI, release builds and the publisher each list five platforms. Editing only one list can skip a compatibility check or leave a verified binary out of a release.

## What Changes

Use the release helper to list targets for both workflows and derive the expected assets from the same Go table. Keep the existing toolchains, build commands and publication checks.

## Capabilities

The supported platforms and release format stay unchanged.

## Impact

Only the CI and release workflows, their runner helper, tests and contributor documentation change.
