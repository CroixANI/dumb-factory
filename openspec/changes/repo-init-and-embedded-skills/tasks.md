# Tasks

## 1. Embedded procedures and workers

- [ ] 1.1 Bundle generic `implement-issue`, `review-pr`, `fix-review`, `resolve-conflict` and `archive-milestone` Markdown with `go:embed`. Implement read-only resolution and unit-test precedence, missing files, legacy paths and unsafe overrides. Run all `AGENTS.md` checks.
- [ ] 1.2 Preserve omitted versus explicit paths in configuration and setup. Map existing coder/reviewer configuration to worker bindings. Test legacy config, disabled workers and distinct model settings. Run all `AGENTS.md` checks.

## 2. Integration

- [ ] 2.1 Integrate bindings and resolution into issue, review, fix, conflict and archive prompts (depends on 1.1, 1.2). Test clean startup twice, no setup writes or label provisioning, offline operation without OpenSpec CLI and unchanged response validation. Run all `AGENTS.md` checks and cross-build with `CGO_ENABLED=0`.
- [ ] 2.2 Update onboarding, setup and README examples (depends on 2.1). Explain override precedence, opt-in OpenSpec, required host tools and normal task writes. Verify examples with configuration tests and run all `AGENTS.md` checks.
