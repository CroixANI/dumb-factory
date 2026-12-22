# Design

## Context

Setup runs before repository locking. Different repositories can also share a configuration path.

## Goals / Non-Goals

Preserve the previous file until publication. Keep the existing setup questions, defaults and JSON encoding.

## Decisions

Extract the store's temporary file writer into a shared internal package so configuration stays independent of telemetry. Stage in the destination directory, set mode `0600`, write, sync and close before publication. A rename replaces the directory entry without truncating the old file or inheriting its permissions.

First-run setup uses the same hard-link operation as new review records. Checking for existence before renaming would leave a race. Linking a complete file decides the winner in one operation. Propagate a conflict so the losing process stops before using settings the user did not save.

## Risks / Trade-offs

- Filesystems without hard links reject setup. Propagate the error to keep the destination safe.
- Temporary name removal after a successful link is best effort. Publication has already committed.
- Replacement follows platform rename guarantees. File sync alone cannot guarantee directory persistence after power loss.
