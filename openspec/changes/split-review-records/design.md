## Decisions

Keep the store handle, repository ownership checks, per-PR locks, capacity reservations and file operations together. Their lifetimes overlap during a save. Moving them into another package would require exposing private state.

Group the JSON types, limits, sentinel errors and value helpers in the model. Separate validation of one snapshot from checks that compare successive revisions. Loading a record needs the former, while saving an update needs both.

Keep the preserved fix and review comment dispatch methods side by side. Each holds the PR lock through revalidation, the pending write and the callback. Their guards and save arguments differ, so sharing a new helper would make those differences harder to verify.

## Risks and verification

An accidental edit during the move could change JSON tags, error text or the order of effects. Compare the full source of each non-import declaration against the original file and run the existing storage, concurrency and dispatch tests under the race detector.
