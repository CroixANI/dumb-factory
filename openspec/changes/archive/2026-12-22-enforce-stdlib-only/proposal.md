## Why

A successful build can miss imports in tests, scripts or files for a different platform. It can also leave an unused module requirement unnoticed.

## What Changes

- Check Go imports and module declarations independently in the root package's short and full test suites.
- Exercise each failure with an isolated fixture.

## Capabilities

This enforces the existing repository policy. Factory behavior stays the same.

## Impact

Only tests need the Go toolchain. The factory binary, module files and CI workflow stay unchanged.
