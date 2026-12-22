# Tasks

## 1. Version Injection & Update Config

- [ ] 1.1 Inject build version (`-X main.Version=${VERSION}`) in `.github/workflows/release.yml`, add `Version = "dev"` and `--version` flag in `main.go`, add optional `UpdateConfig` (`channel`, `soak_days`, `check_interval_hours`) to `internal/config/config.go` with safe `"manual"` default, and verify with unit tests in `internal/config/config_test.go` plus all `AGENTS.md` checks.

## 2. Updater Engine & Verification

- [ ] 2.1 Create `internal/updater` (`semver.go`, `updater.go`, `updater_test.go`) implementing SemVer parsing/comparison, Major-version breaking-change guard, prerelease filtering, `manual`/`latest`/`stable` (`soak_days` + hotfix detection) release selection, manual installation via GitHub Release asset + `SHA256SUMS.txt` download and SHA-256 verification, and atomic binary replacement; verify with comprehensive unit tests (including mock HTTP server, bad checksum rejection, soaking edge cases) plus all `AGENTS.md` checks.

## 3. Discovery and dashboard

- [ ] 3.1 Wire bounded idle checks and `dumb-factory update --check` to the shared selector. Test throttling, development builds, busy slots, errors and continued dispatch. For every channel verify metadata-only requests, no binary writes and no process exit or restart.
- [ ] 3.2 Publish availability via the snapshot writer and terminal log. Test both static and live views for versions, trusted release link, notice removal and absence of install controls.

## 4. Manual installation and documentation

- [ ] 4.1 Connect the verified installer only to explicit `dumb-factory update`. Test successful replacement, missing or incorrect checksums, cleanup, manual startup instructions and operation without a supervisor.
- [ ] 4.2 Document notices, channel selection, stopping the factory, installing and starting manually in the README, tool setup, architecture and operations guides. Run cross-platform builds with `CGO_ENABLED=0` and all repository checks.
