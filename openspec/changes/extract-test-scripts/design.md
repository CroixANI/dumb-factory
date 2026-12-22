# Design

## Context

Tests install temporary executables under Git, gh and agent names. Some run with an isolated PATH, maintain a local Git remote or require a child to retain pipes after its parent exits.

## Goals / Non-Goals

Eliminate shell interpreters and scripts from tests while preserving process boundaries, failure injection, assertions and parallel isolation. Keep production code and CI workflows unchanged.

## Decisions

Install the current Go test executable under the expected command name. Resolve the scenario from adjacent test data before running the test suite. Keep role behavior in test code and share only fixture plumbing and common operations. Use Go file, process and time APIs and invoke Git directly. Handle native executable suffixes and keep tests that rely on Unix signals or Linux state paths platform-specific.

## Risks / Trade-offs

Race builds can delay helper exit. Limit that delay for child commands. Keep per-command state in temporary directories, avoid overwriting linked binaries and preserve exit codes. Verify the full race suite, restricted PATH and cross-platform test compilation.
