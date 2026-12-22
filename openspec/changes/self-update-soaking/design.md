# Design

## Context

`.github/workflows/release.yml` already publishes 5 cross-platform binaries (`dumb-factory-<ver>-<os>-<arch>[.exe]`) alongside `SHA256SUMS.txt` to GitHub Releases. Operators can run the factory directly in a terminal and choose their own maintenance window. See `proposal.md` and `specs/self-update-delivery/spec.md`.

## Goals / Non-Goals

**Goals:**
- Pure Go stdlib implementation (`net/http`, `crypto/sha256`, `encoding/hex`, `os`) with zero extra dependencies.
- Conservative default (`channel: "manual"`), explicit opt-in for `"latest"` or `"stable"` (default `soak_days: 30`).
- Cryptographic verification against `SHA256SUMS.txt` + atomic replacement + zero interruption of running slots.

**Non-Goals:**
- Automatic installation, dashboard write actions, process restart or supervisor integration.
- In-place migration of breaking Major (`v2`) configs (Major upgrades remain manual).
- Automatic OS package manager (`apt`/`pacman`/`brew`) integration.

## Decisions

### 1. SemVer & Soaking Selector (pure testable logic)
- Parse `X.Y.Z` (ignoring optional `release/` or `v` prefix; flag `-prerelease` suffix).
- Eligibility for current version `cur` and release list `R` at time `now`:
  - Filter out prereleases, drafts, and releases with `r.Major != cur.Major` (except when `cur.Major == 0` -> allow `0.y.z` minor/patch upgrades, logging a notice if `1.0.0` appears) or `r <= cur`.
  - Under `"manual"` (default) or `"latest"`: pick highest SemVer in filtered set.
  - Under `"stable"`: keep only releases where `now.Sub(r.PublishedAt) >= time.Duration(soakDays)*24*time.Hour` AND no newer patch release within the same `Major.Minor` was published within the last `soakDays` (indicating an active hotfix cycle on that minor line); pick highest remaining SemVer.

### 2. Read-only discovery

- At idle, schedule a bounded metadata request at most once per `update.check_interval_hours` (default 24). Skip development builds. A failed request must not block dispatch or change worker state.
- Share the selector with `dumb-factory update --check`. Neither path fetches assets, writes the executable, stops the running factory or requests a restart.
- Publish availability through the existing snapshot writer. Render the running and candidate versions and a link to the project’s GitHub release in static HTML and the live dashboard. Build the link from the fixed repository and validated tag. Log the same notice when running headless. Clear the notice on a successful check with no candidate.
- Keep the dashboard read-only. No browser request to GitHub is necessary to render the notice.

### 3. Explicit installation

Only `dumb-factory update` may enter this path. Resolve the candidate again under the configured policy. Tell the operator to stop the factory before installation and start it manually afterwards.

- Expected asset name: `dumb-factory-<ver>-<runtime.GOOS>-<runtime.GOARCH>` (+ `.exe` on Windows).
- Download `SHA256SUMS.txt` and binary asset to temp files in `filepath.Dir(execPath)` (same filesystem guarantees atomic `os.Rename`).
- Compute `sha256.Sum256` and compare constant-time (`subtle.ConstantTimeCompare` / hex equality) against the matching line in `SHA256SUMS.txt`.
- Preserve executable mode (`0755`), rename temp file over `execPath` (on Windows: rename running `.exe` to `.exe.old` first, then rename new binary into place).
- Report the installed version and manual startup instructions. Never signal other processes, re-exec or rely on a supervisor.

## Risks / Trade-offs

- **Private repository releases require GitHub auth** → Use `gh api` / `gh release download` or `GITHUB_TOKEN` when available, falling back to unauthenticated GitHub REST API for public repos.
- **Dev builds** → Report unavailable version information and skip installation when the current SemVer is unknown.
- **Release integrity** → Reject a missing or mismatched checksum before replacement. The checksum detects corruption and relies on the same release source as the binary.
