# Design

## Context

The tests create temporary git, gh and agent commands. Some run with a restricted PATH, a changed working directory or parallel subtests. The production binary must remain independent of shell interpreters.

## Goals / Non-Goals

Make multi-step stubs readable as shell files while preserving command responses, stream ordering, exit codes, temporary permissions and assertions. Keep small one-off command fragments local. Leave GitHub Actions and runtime code unchanged.

## Decisions

Embed scripts from package-local testdata in test files only. This catches missing fixtures during compilation and works when subprocesses change directories. Keep scripts in Git as data with LF line endings. Install executable copies in the same temporary directories as before. Use quoted environment variables or adjacent data files for dynamic values. Keep parallel tests independent of process-wide environment changes.

## Risks / Trade-offs

Moving paths or changing how data reaches a stub can break restricted PATH tests and quota or concurrency scenarios. Syntax-check the extracted files, run the affected tests and the full race suite, and verify that the production dependency graph embeds no shell fixture.
