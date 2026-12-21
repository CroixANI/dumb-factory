# Tasks

## 1. Embedded procedures and workers

- [ ] 1.1 Bundle generic `implement-issue`, `review-pr`, `fix-review`, `resolve-conflict` and `archive-milestone` Markdown with `go:embed`. Implement read-only resolution and unit-test precedence, missing files, legacy paths and unsafe overrides. Run all `AGENTS.md` checks.
- [ ] 1.2 Preserve omitted versus explicit paths in configuration and setup. Map existing coder/reviewer configuration to worker bindings. Test legacy config, disabled workers and distinct model settings. Run all `AGENTS.md` checks.
- [ ] 1.3 Add opt-in coder pair allowlists and issue label resolution (depends on 1.2). Test disabled and unlabeled cases, single and combined overrides, case matching, omitted CLI defaults, conflicting labels, invalid pairs and corrected labels. Run all `AGENTS.md` checks.

## 2. Integration

- [ ] 2.1 Integrate bindings and resolution into issue, review, fix, conflict and archive prompts (depends on 1.1, 1.2). Test clean startup twice, no setup writes or label provisioning, offline operation without OpenSpec CLI and unchanged response validation. Run all `AGENTS.md` checks and cross-build with `CGO_ENABLED=0`.
- [ ] 2.2 Apply resolved coder settings per assignment and expose them in attempt telemetry and the dashboard (depends on 1.3, 2.1). Test CLI arguments, two-slot isolation, retries after quota pauses, fixes, conflict repair, unchanged reviewer and archive settings, and continued dispatch after invalid labels. Run all `AGENTS.md` checks.
- [ ] 2.3 Update worker and skill resolution diagrams in `docs/architecture.md`, onboarding in `docs/repo-setup.md`, settings in `docs/tool-setup.md` and README examples (depends on 2.2). Include allowlist configuration and examples of assigning labels during task decomposition. Explain override precedence, opt-in OpenSpec, required host tools and normal task writes. Verify examples with configuration tests and run all `AGENTS.md` checks.
