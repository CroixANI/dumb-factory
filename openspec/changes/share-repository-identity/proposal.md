## Why

Setup, storage and review markers check the same owner and repository limits independently. Git and GitHub also repeat a second, more permissive check for repository paths. A change to any one copy can make a saved configuration unusable or prevent a valid origin from being recognized.

## What Changes

- Share repository parsing and component rules across callers.
- Exercise the differences between interactive input, local ownership and remote paths with one table of examples.

## Capabilities

Existing behavior stays unchanged.

## Impact

The CLI, configuration, store, delivery and Git and GitHub adapters use a small standard library package. Existing configurations, state directories, lock files and review keys continue to work without migration.
