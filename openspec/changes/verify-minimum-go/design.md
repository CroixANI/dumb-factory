# Design

## Context

The release workflow calls CI with the full suite. The required lint job already builds all five targets while the test job runs in parallel.

## Goals / Non-Goals

Check source compatibility on every CI invocation. Keep tests, vet, lint and published binaries on Go 1.27.

## Decisions

- Pin Go 1.21.0 and set `GOTOOLCHAIN=local` for its builds so a newer compiler cannot mask a raised minimum.
- Share the five CGO-disabled build commands through a YAML anchor. A Linux-only check would miss platform-specific APIs.
- Run the minimum build first with setup-go caching disabled and a temporary Go build cache. The existing Go 1.27 setup then owns the persistent cache and selects the compiler for all subsequent checks.

## Risks / Trade-offs

Cold cross-compilation adds time to lint. Limiting the extra work to builds keeps the race suite on a single toolchain.
