## Why

The scheduler separates pure issue selection from orchestration. Storage, configuration and the dashboard also have distinct roles. New imports can cross these boundaries while the application still builds.

## What Changes

- Check direct production imports in scheduling, store, dashboard, factory and config.
- Document the dependencies that each package needs and exercise both accepted and rejected imports.

## Capabilities

Runtime behavior stays unchanged.

## Impact

Only package tests, their shared import scanner and architecture documentation change.
