# Tasks

## 1. Configuration & Persistent Slot Manager

- [ ] 1.1 Add `WorktreeMode` (`"persistent"` | `"ephemeral"`, default `"persistent"`) and `WorktreeKeepPaths` (`[]string`) to `internal/config/config.go` with `EffectiveWorktreeMode()` and validation, update `docs/tool-setup.md`, and verify with unit tests in `internal/config/config_test.go` plus all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`).

- [ ] 1.2 Extend `git.WorktreeManager` with `PrepareSlot(ctx context.Context, slot int, keepPaths []string)` and `ReleaseSlot` under the existing repository lock, using `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/`. Reuse the manager's mutex and pinned base resolution. Check pending shutdown records, ownership and branch-worktree protection before destructive operations. Abort leftover rebase, merge or cherry-pick state, detach and reset to the resolved SHA, and run `git clean -fdx` with the validated exclusions passed in `keepPaths`. Verify with real temporary Git repositories, covering drain followed by restart and refused reuse, dirty-state cleanup, keep-path preservation, duplicate reservation, foreign clone rejection, independent repositories and history survival, plus all `AGENTS.md` checks.

## 2. Integration & Documentation

- [ ] 2.1 After 1.1 and 1.2, use the configuration and scheduler-assigned slot already passed into `internal/delivery` to select persistent or ephemeral preparation and cleanup for `Delivery.RunIssue`. Pass the slot and the validated `WorktreeKeepPaths` from that configuration to each `PrepareSlot` call. Keep the repository lock in both modes and retain the existing named checkout paths for standalone conflict repair, verified PR review resume and archive runs. Update `docs/architecture.md` and `README.md`, and verify with unit tests, `CGO_ENABLED=0` cross-platform builds and all `AGENTS.md` checks.
