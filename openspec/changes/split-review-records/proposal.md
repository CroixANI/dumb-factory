## Why

Review record storage, dispatch and validation share a 1,358-line file. Finding the rules for a single record or comparing the two dispatch paths requires scanning unrelated code.

## What Changes

- Keep persistence and locking together in `review_records.go`.
- Move the record model, guarded dispatch, record validation and transition checks into sibling files in `internal/store`.

## Capabilities

The requirements for `pr-review-resume` stay unchanged.

## Impact

Only the layout of Go declarations in `internal/store` changes. Existing callers and saved records need no migration.
