# Design

## Context

`.github/workflows/release.yml` already publishes 5 cross-platform binaries (`dumb-factory-<ver>-<os>-<arch>[.exe]`) alongside `SHA256SUMS.txt` to GitHub Releases. Headless server users want hands-off updates that never break working installations. See `proposal.md` and `specs/self-update-delivery/spec.md`.

## Goals / Non-Goals

**Goals:**
- Pure Go stdlib implementation (`net/http`, `crypto/sha256`, `encoding/hex`, `os`) with zero extra dependencies.
- Conservative default (`channel: "manual"`), explicit opt-in for `"latest"` or `"stable"` (default `soak_days: 30`).
- Cryptographic verification against `SHA256SUMS.txt` + atomic replacement + zero interruption of running slots.

**Non-Goals:**
- In-place migration of breaking Major (`v2`) configs (Major upgrades remain manual).
- Automatic OS package manager (`apt`/`pacman`/`brew`) integration.

## Decisions

### 1. SemVer & Soaking Selector (pure testable logic)
- Parse `X.Y.Z` (ignoring optional `release/` or `v` prefix; flag `-prerelease` suffix).
- Eligibility for current version `cur` and release list `R` at time `now`:
  - Filter out prereleases, drafts, and releases with `r.Major != cur.Major` (except when `cur.Major == 0` -> allow `0.y.z` minor/patch upgrades, logging a notice if `1.0.0` appears) or `r <= cur`.
  - Under `"latest"`: pick highest SemVer in filtered set.
  - Under `"stable"`: keep only releases where `now.Sub(r.PublishedAt) >= time.Duration(soakDays)*24*time.Hour` AND no newer patch release within the same `Major.Minor` was published within the last `soakDays` (indicating an active hotfix cycle on that minor line); pick highest remaining SemVer.

### 2. Asset Download, SHA-256 Verification & Atomic Replace
- Expected asset name: `dumb-factory-<ver>-<runtime.GOOS>-<runtime.GOARCH>` (+ `.exe` on Windows).
- Download `SHA256SUMS.txt` and binary asset to temp files in `filepath.Dir(execPath)` (same filesystem guarantees atomic `os.Rename`).
- Compute `sha256.Sum256` and compare constant-time (`subtle.ConstantTimeCompare` / hex equality) against the matching line in `SHA256SUMS.txt`.
- Preserve executable mode (`0755`), rename temp file over `execPath` (on Windows: rename running `.exe` to `.exe.old` first, then rename new binary into place).

### 3. Idle-only periodic check & `dumb-factory update`
- Periodic check runs inside `onIdle` at most once per `check_interval_hours` (default 24h).
- When auto-installed under `"latest"` or `"stable"`, exit with a clean status so `systemd` (`Restart=always`) starts the updated binary cleanly (or re-exec via `syscall.Exec` on Unix when appropriate; clean exit with clear log works uniformly under systemd/Docker/supervisord on all OSes!).
- Explicit `dumb-factory update [--check]` lets operators check or trigger an update on demand.

## Risks / Trade-offs

- **Private repository releases require GitHub auth** → Use `gh api` / `gh release download` or `GITHUB_TOKEN` when available, falling back to unauthenticated GitHub REST API for public repos.
- **Dev builds (`Version == "dev"`)** → Never auto-update `"dev"` builds during periodic checks (only explicit `dumb-factory update --force` or versioned release builds).
