# Tasks

## 1. Version Injection & Update Config

- [ ] 1.1 Inject build version (`-X main.Version=${VERSION}`) in `.github/workflows/release.yml`, add `Version = "dev"` and `--version` flag in `main.go`, add optional `UpdateConfig` (`channel`, `soak_days`, `check_interval_hours`) to `internal/config/config.go` with safe `"manual"` default, and verify with unit tests in `internal/config/config_test.go` plus all `AGENTS.md` checks.

## 2. Updater Engine & Verification

- [ ] 2.1 Create `internal/updater` (`semver.go`, `updater.go`, `updater_test.go`) implementing SemVer parsing/comparison, Major-version breaking-change guard, prerelease filtering, `manual`/`latest`/`stable` (`soak_days` + hotfix detection) release selection, GitHub Release asset + `SHA256SUMS.txt` download and SHA-256 verification, and atomic binary replacement; verify with comprehensive unit tests (including mock HTTP server, bad checksum rejection, soaking edge cases) plus all `AGENTS.md` checks.

## 3. CLI Subcommand, Idle Check & Docs

- [ ] 3.1 Wire `dumb-factory update [--check]` subcommand and idle-only periodic update check (`onIdle`, skipping `"dev"` builds and active slots) into `main.go` (depends on 1.1, 2.1), update `docs/tool-setup.md`, `docs/architecture.md`, and `README.md`, and verify with unit tests, `CGO_ENABLED=0` cross-platform builds, and all `AGENTS.md` checks.
