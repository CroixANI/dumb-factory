# Tasks

## 1. Embedded Assets & Skill Resolution

- [ ] 1.1 Create `internal/assets` (`assets.go`, `assets_test.go`, `embed/` templates and generic default skills for `implement-issue`, `review-pr`, `archive-milestone`) using `go:embed` and `ResolveSkill(repoRoot, configuredPath, defaultRelPath, embeddedKey)`; verify precedence (explicit path, repo default, embedded fallback, explicit missing error) with unit tests plus all `AGENTS.md` checks.

## 2. `dumb-factory init` Subcommand & Wiring

- [ ] 2.1 Create `internal/initcmd` (`init.go`, `init_test.go`) implementing `dumb-factory init [--force] [--skip-labels]` to scaffold skills and `.github/` templates non-destructively and optionally provision GitHub labels via `gh`; wire subcommand dispatch and `assets.ResolveSkill` into `main.go`, `review_loop.go`, `lifecycle.go`, and `internal/config/config.go` (making `workflow_skill` optional); verify with unit tests, `CGO_ENABLED=0` cross-platform builds, and all `AGENTS.md` checks.

- [ ] 2.2 Update `docs/repo-setup.md`, `docs/tool-setup.md`, and `README.md` (depends on 2.1) to highlight one-command `dumb-factory init` onboarding and embedded skill fallback, and verify all `AGENTS.md` checks pass.
