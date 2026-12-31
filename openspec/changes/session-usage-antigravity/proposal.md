# Proposal

## Why

[Session usage](../session-usage/proposal.md) records the sessions of Claude Code and Codex outside factories. Maintainers also use Antigravity directly and as an author or a reviewer in T3 Code. Without it, the total of a pull request misses this work.

Antigravity stores its usage in SQLite files with protobuf values. We know the format only from notes of other tools. It therefore needs a check of real files and a reader, which the other harnesses do not need.

## What Changes

- The maintainer checks real Antigravity files before any code is written.
- Add a small read-only reader for these SQLite files, with the Go standard library only.
- Add the provider `antigravity` to `dumb-factory session record`, with and without `--cwd`, and to the skill `record-session`.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `session-usage`: supports Antigravity in addition to Claude Code and Codex.

## Impact

The package that reads session files gets the reader and one more harness. The record and the page keep their form. The command never changes the files of Antigravity and makes no network or model call.

The change is blocked by [session usage](../session-usage/proposal.md), which creates the capability. It is planned for `release/0.0.14`.
