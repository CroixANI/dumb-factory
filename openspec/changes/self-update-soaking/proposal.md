# Proposal

## Why

When `dumb-factory` runs unattended on headless servers (such as a home server or VPS without an attached monitor), manually rebuilding or downloading binaries for every patch/minor release is tedious and easy to forget. Adding a built-in, cryptographically verified self-update mechanism with configurable update channels — including a "release soaking" stability window that skips brand-new releases until they have aged without hotfixes — keeps headless deployments safely up to date while never crossing breaking Major version boundaries automatically.

## What Changes

- Embed the build version (`var Version = "dev"`) via `-ldflags "-X main.Version=${VERSION}"` in `.github/workflows/release.yml` and add a `--version` CLI flag.
- Add an optional `update` configuration block in `config.json`:
  - `channel`: `"manual"` (default — check/notify only, never auto-replace), `"latest"` (auto-update to newest compatible non-Major release), or `"stable"` (auto-update only to a compatible release published at least `soak_days` ago with no newer patch hotfix superseding it).
  - `soak_days`: integer number of days a release must age in `"stable"` channel (default `30`).
  - `check_interval_hours`: periodic check frequency (default `24`).
- Add `internal/updater` package:
  - Queries GitHub Releases (`CroixANI/dumb-factory`) via stdlib `net/http` (or `gh api`) and evaluates SemVer eligibility:
    - Never upgrades across a **Major** version boundary (`X.y.z` -> `(X+1).0.0` is treated as a breaking change and only logged with a warning).
    - Skips pre-releases (`-alpha`, `-rc`, etc.).
    - Applies channel policy (`manual`, `latest`, `stable` with `soak_days`).
  - Downloads the matching OS/arch binary asset AND `SHA256SUMS.txt`, verifies the SHA-256 digest before touching the installed executable, and replaces the binary atomically (temp file + rename in same directory, with safe Windows rename handling).
- Provide both an explicit `dumb-factory update` CLI subcommand and optional idle-only periodic background checks during the main loop (never interrupting active worker slots; optionally re-execing or exiting cleanly for a supervisor like `systemd` to restart).

## Capabilities

### New Capabilities
- `self-update-delivery`: SemVer-safe, SHA-256-verified self-update engine with `manual`/`latest`/`stable` (release soaking) channels, Major-version breaking-change protection, `dumb-factory update` subcommand, and idle-only periodic update checks.

### Modified Capabilities
<!-- Existing release.yml gains -X main.Version ldflag while keeping all 5 cross-platform binaries and SHA256SUMS.txt. -->

## Impact

- `.github/workflows/release.yml`: pass `-X main.Version=${VERSION}` in `go build -ldflags`.
- `internal/config`: add optional `Update *UpdateConfig` (`channel`, `soak_days`, `check_interval_hours`).
- `internal/updater` (new): SemVer parser/comparator, channel/soaking selector, asset downloader, SHA-256 verifier against `SHA256SUMS.txt`, and atomic self-replacement + unit tests.
- `main.go`: add `Version`, `--version` flag, `dumb-factory update` subcommand, and idle-only periodic check hook.
- `docs/tool-setup.md`, `docs/architecture.md`, `README.md`.
