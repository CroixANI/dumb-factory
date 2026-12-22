# Proposal

## Why

The source installation guide promises Go 1.21. Building only with Go 1.27 can miss a dependency on a newer standard library API in platform-specific code.

## What Changes

- Build all five release targets with Go 1.21.0 in the required lint job.
- Document which checks use each Go version.

## Capabilities

No product behavior changes. This change verifies the existing source build requirement.

## Impact

CI and contributor documentation only. The module version and release toolchain stay unchanged.
