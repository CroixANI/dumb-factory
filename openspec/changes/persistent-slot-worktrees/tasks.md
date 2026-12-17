# Tasks

## 1. Configuration & Persistent Slot Manager

- [ ] 1.1 Add `WorktreeMode` (`"persistent"` | `"ephemeral"`, default `"persistent"`) and `WorktreeKeepPaths` (`[]string`) to `internal/config/config.go` with `EffectiveWorktreeMode()` and validation, update `docs/tool-setup.md`, and verify with unit tests in `internal/config/config_test.go` plus all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`).

- [ ] 1.2 Extend `internal/git/worktree.go` with persistent slot management (`PrepareSlot`, `ReleaseSlot`), in-process slot reservations under the repository lock for `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/`, deterministic reset/clean (`rebase/merge --abort`, `checkout --detach --force`, `reset --hard`, `clean -fdx` with validated `worktree_keep_paths` exclusions), and keeping `PrepareNamed`/`CleanupNamed` ephemeral; verify with real temporary-git-repo unit tests in `internal/git/worktree_test.go` (including dirty-state leakage, keep-path preservation, and duplicate reservation, foreign clone rejection, independent repositories and history survival) plus all `AGENTS.md` checks.

## 2. Integration & Documentation

- [ ] 2.1 Require the repository lock from `progress-and-cost-dashboard` in both modes. Wire `worktree_mode` and `worktree_keep_paths` into `main.go` (depends on 1.1, 1.2) so `issueWorker` uses persistent slot worktrees in `"persistent"` mode and ephemeral issue worktrees in `"ephemeral"` mode, update `docs/architecture.md` and `README.md`, and verify with unit tests, `CGO_ENABLED=0` cross-platform builds, and all `AGENTS.md` checks.
