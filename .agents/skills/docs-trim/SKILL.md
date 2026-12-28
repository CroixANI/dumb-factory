---
name: docs-trim
description: Review dumb-factory documentation against the current code and shorten it without losing meaning. Use when the maintainer asks to simplify, shorten or reorganize README.md and docs/*.md, or to split a large topic into its own document. Exclude OpenSpec files and automated issue, PR review and archive jobs.
---

# Trim documentation

Use this skill for `CroixANI/dumb-factory` when the maintainer asks to simplify or reorganize documentation. Answer the maintainer in Russian. Write repository content in English, following the Documentation rules in [AGENTS.md](../../../AGENTS.md).

**Scope.** Edit `README.md`, `CONTRIBUTING.md` and Markdown files in `docs/`. Do not read or edit `openspec/` or the OpenSpec skills. Do not edit code, skills or CI in the same pull request. Do not change facts that you cannot verify; keep them and say so in the report.

## Steps

1. **Prepare.** Synchronize with `main` and work on a dedicated branch. Create temporary files in one directory made with `mktemp -d` and delete it before you finish.
2. **Inventory.** Count words per file. Read every file in scope. List what each file is for, which files repeat each other, and which headings other files link to (see [the checklist](references/checklist.md)).
3. **Compare with the code.** Read the code that changed since the last documentation pass (`git log` on the touched packages). Check flags, defaults, file names, exit codes and stage and status names against the source. Fix every claim that no longer matches.
4. **Decide.** For each file, choose one action: keep, shorten, split into a new document, or merge. Split a topic out when it has its own reader and its own commands, such as the dashboard or the hub. Present a large restructuring to the maintainer before you start it.
5. **Edit.** Apply the [shortening rules](references/checklist.md#shortening-rules). Keep every heading that another document links to, or update the links in the same pull request. Replace a moved section with a one-line pointer when readers may look for it in the old place.
6. **Check.** Run the [link and anchor check](references/checklist.md#link-and-anchor-check) and fix every broken link. Run the checks that [AGENTS.md](../../../AGENTS.md) lists. Run `git diff --cached --check`.
7. **Deliver.** Stage files by name, commit and open one pull request. Describe what moved where and give the word counts before and after. Never merge it.

## Report

Return a concise Russian report: what you shortened and by how much, which documents are new and where each topic moved, what you verified against the code, what you kept without verification, and any check that you could not run.
