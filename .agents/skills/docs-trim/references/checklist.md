# Documentation trim checklist

## Inventory

- Count words per file with the tools of the repository checkout. Record the numbers for the report.
- Find inbound links before you move or rename anything. Search for the file name and for each heading anchor across all Markdown files, including `.agents/skills/**/references/`. Skills cannot be changed in a documentation pull request, so keep every anchor that a skill links to.
- Note what each file is for. The README is an entry point with a command table. `docs/tool-setup.md` is the configuration reference. `docs/operations.md` is the runtime reference. `docs/dashboard.md` and `docs/hub.md` describe the interfaces. `docs/architecture.md` explains the design. `docs/roadmap.md` lists releases. `docs/design/` holds interface design.

## Shortening rules

- Keep what a reader can observe: commands, flags, files, defaults, outputs, exit codes and failure modes.
- Cut retelling of code, internal protocols, field-by-field schemas that a test pins, micro-behavior of the interface, and history that the roadmap or Git already holds.
- Replace long tables and repeated paragraphs with one statement and a link to the file that owns the fact.
- Prefer short sentences, active voice and one term per concept. Remove sales language and filler.
- Keep planned and shipped behavior apart.
- Keep warnings that prevent data loss, security mistakes or accidental writes to a repository.
- Do not add comments, TODOs or notes about the editing process.

## Link and anchor check

Check every relative link in every Markdown file outside `openspec/`, `.git` and local tool folders. Resolve the path from the file that holds the link. For a link with a fragment, build the anchors of the target file the way GitHub does: lowercase the heading, remove punctuation other than hyphens, replace spaces with hyphens and number repeated anchors. Fix every missing file and every missing anchor. A placeholder link that was already broken before your change may stay. Mention it in the report.

Do not add a script or an interpreter call to the repository for this check. Use the tools of your session and keep any helper in the temporary directory.

## Before the pull request

- Every changed claim about flags, defaults and exit codes matches the source.
- No heading that another document links to has disappeared.
- New documents are listed in the README documentation list.
- The checks from AGENTS.md pass, and the temporary directory is removed.
