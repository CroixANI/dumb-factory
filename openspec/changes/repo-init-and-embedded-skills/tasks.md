# Tasks

## 1. Embedded procedures and workers

- [ ] 1.1 Bundle generic `implement-issue`, `review-pr`, `fix-review`, `resolve-conflict` and `archive-milestone` Markdown with `go:embed`. Implement read-only resolution and unit-test precedence, missing files, legacy paths and unsafe overrides. Run all `AGENTS.md` checks.
- [ ] 1.2 Preserve omitted versus explicit paths in configuration and setup. Map existing coder/reviewer configuration to worker bindings. Test legacy config, disabled workers and distinct model settings. Run all `AGENTS.md` checks.
- [ ] 1.3 Add opt-in coder pair allowlists and issue label resolution (depends on 1.2). Test disabled and unlabeled cases, single and combined overrides, case matching, omitted CLI defaults, conflicting labels, invalid pairs and corrected labels. Run all `AGENTS.md` checks.

## 2. Integration

- [ ] 2.1 Integrate bindings and resolution into issue, review, fix, conflict and archive prompts (depends on 1.1, 1.2). Test clean startup twice, no setup writes or label provisioning, offline operation without OpenSpec CLI and unchanged response validation. Run all `AGENTS.md` checks and cross-build with `CGO_ENABLED=0`.
- [ ] 2.2 Apply resolved coder settings per assignment and expose them in attempt telemetry and the dashboard (depends on 1.3, 2.1). Test CLI arguments, two-slot isolation, retries after quota pauses, fixes, conflict repair, unchanged reviewer and archive settings, and continued dispatch after invalid labels. Run all `AGENTS.md` checks.
- [ ] 2.3 Update worker and skill resolution diagrams in `docs/architecture.md`, onboarding in `docs/repo-setup.md`, settings in `docs/tool-setup.md` and README examples (depends on 2.2, 3.6, 3.7). Include allowlist configuration and examples of assigning labels during task decomposition. Explain override precedence, opt-in OpenSpec, required host tools and normal task writes. Document the `repository` block, the host check step and its failure outcomes, and the mapping to `setupCommands` in `docs/open-factory-spec.md`. Verify examples with configuration tests and run all `AGENTS.md` checks.

## 3. Repository commands

- [ ] 3.1 Add the `repository` block to the configuration with validation, load and save. Test argument lists, names, duplicates, the timeout range and a config without the block. Run all `AGENTS.md` checks.
- [ ] 3.2 Derive the Claude allowed commands from the checks and remove the Go tools from the built-in list (depends on 3.1, tracked in #635). List the checks in coder prompts. Test both permission modes, the denied Git commands and the prompt text. Run all `AGENTS.md` checks.
- [ ] 3.3 Run setup commands after worktree preparation (depends on 3.1). Test order, the first failure, cancellation and the time limit with `internal/testcmd`. Run all `AGENTS.md` checks.
- [ ] 3.4 Add the host check runner (depends on 3.1): process group, time limit, bounded output and a typed result per check. Record each check as a step in run telemetry. Test pass, failure, timeout and cancellation. Run all `AGENTS.md` checks.
- [ ] 3.5 Run the checks before issue publication with two coder repairs (depends on 3.4). Test a pass, a repaired failure, spent repairs with retained work and a quota pause during repair. Run all `AGENTS.md` checks.
- [ ] 3.6 Run the checks before the push of a review fix and of a conflict repair (depends on 3.5). Test both paths and explicit resume. Run all `AGENTS.md` checks.
- [ ] 3.7 Make tracked rule files optional in headless Antigravity review evidence. Test a repository without `AGENTS.md` and `openspec/config.yaml`, and a missing referenced OpenSpec document. Run all `AGENTS.md` checks.
