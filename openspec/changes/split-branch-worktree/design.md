## Context

Preparation, explicit release and manager shutdown share a lease map and a mutex. External Git processes can still replace a checkout or its registration while the manager holds that mutex. A failed add can leave a checkout with a running hook.

## Decisions

Keep the handle, public errors, preparation and checkout verification in `branch_worktree.go`. Move whole declarations within the package so callers keep the same locking and cleanup contexts.

- `branch_worktree_release.go` keeps `Release`, `Retain`, failed preparation cleanup, lease transitions and lock reconciliation together. Both paths through `releaseLocked` share its local unlock function. Extracting it would separate the fresh registration and marker checks from the decision to unlock, recheck ownership and remove the worktree.
- `branch_worktree_ownership.go` groups the attempt token, private marker and registration checks. A matching path alone cannot prove ownership. The manager's lease and selective cleanup helpers protect retained paths, including aliases, during reuse and shutdown.
- `worktree_metadata.go` groups porcelain parsing, path comparison, linked Git directories and operation markers. Branch reservation checks also serve ordinary branch preparation and preserved pushes, so these readers remain independent of a particular lease.
- `branch_worktree_preserve.go` groups publication and ancestry checks with ref writes and both object IDs from each HEAD reflog entry. A missing directory requires separate checks of the local branch and any registered HEAD. Release still decides when preservation must finish before cleanup can proceed.

## Verification

Against `8f03b704`, a `go/parser` comparison of source spans found the same 72 non-import declarations byte for byte, including all 58 functions and methods. The combined set of 10 imports and the relative order of the four variable declarations also matched.

`go test -count=1 ./internal/git` passed before and after the move. The existing cases cover replacement registrations, canceled removal, detached commits, missing directories and retained leases.
