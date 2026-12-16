# Proposal

## Why

Onboarding a new GitHub repository to `dumb-factory` currently requires manually copying Issue/PR templates, creating GitHub labels, writing three workflow skills (`implement-issue`, `review-pr`, `archive-milestone`), and specifying skill file paths in `config.json`. Adding a `dumb-factory init` subcommand backed by embedded default skills and templates (`go:embed`) turns repository onboarding into a single command and lets `dumb-factory` fall back to its built-in skills automatically when a repo does not override them.

## What Changes

- Embed canonical default workflow skills (`implement-issue`, `review-pr`, `archive-milestone`) and GitHub Issue/PR templates inside the `dumb-factory` binary via Go `embed.FS` (`internal/assets`).
- Add a `dumb-factory init` CLI subcommand (with `--force` and `--skip-labels` flags):
  - Scaffolds `.agents/skills/{implement-issue,review-pr,archive-milestone}/SKILL.md`, `.github/ISSUE_TEMPLATE/{config,feature,task,bug}.yml`, and `.github/PULL_REQUEST_TEMPLATE.md` without overwriting existing files unless `--force` is passed.
  - Optionally creates standard GitHub labels (`type:feature`, `type:task`, `type:bug`, `agent:ready`, `needs-human-review`) via `gh label create --force` unless `--skip-labels` is set.
- Make `workflow_skill`, `reviewer.skill`, and `archive_skill` truly optional in `config.json`: when omitted (or when the default relative path does not exist in the target repository), `dumb-factory` seamlessly falls back to the embedded skill bundled inside the binary (while still letting any repository override it by placing a file at `.agents/skills/<name>/SKILL.md` or setting a custom path in `config.json`).

## Capabilities

### New Capabilities
- `repo-onboarding-init`: `dumb-factory init` CLI subcommand and embedded default skills/templates (`go:embed`) with safe non-destructive scaffolding, optional GitHub label provisioning, and zero-config embedded skill fallback.

### Modified Capabilities
<!-- Existing skill path configuration continues to override embedded defaults cleanly. -->

## Impact

- `internal/assets` (new): `go:embed` bundle for default skills and GitHub templates + `LoadSkillOrEmbedded(repoRoot, configuredPath, defaultName)` helper.
- `internal/initcmd` (new): `dumb-factory init` command (`--force`, `--skip-labels`, summary output).
- `main.go`, `review_loop.go`, `lifecycle.go`, `internal/config/config.go`: support `init` subcommand dispatch, optional `workflow_skill` in `RunSetup`/config, and embedded skill fallback.
- `docs/repo-setup.md`, `docs/tool-setup.md`, `README.md`.
