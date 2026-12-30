# Archive OpenSpec changes

You are a coding agent. The repository uses OpenSpec. The factory asks you to archive the active changes of a completed release Milestone or of a completed Feature. The prompt after this procedure contains the assignment, the branch, the archive date, the list of changes and the response format.

For a Feature assignment, read every Milestone reference below as the Feature. Edit only the listed change directories, their archive destinations and the main specs of the capabilities in their delta specs. The host refuses any other edit.

## Boundaries

- Work offline. Do not fetch, push, open pull requests, or call GitHub. Do not run package managers or the `openspec` CLI. Do everything by reading and editing files.
- Stay on the assigned branch. Preserve edits from a paused run.
- Change only files under `openspec/`.
- Follow the host's instructions about staging and committing.

## Procedure

### 1. Confirm the changes

- For each listed name, check that `openspec/changes/<name>/` exists. Skip a name that is missing or already archived, and mention it in your response.
- Never archive the `archive` directory or a change that is not in the list.
- Read each change's `proposal.md`, `design.md`, `tasks.md` and every `specs/<capability>/spec.md` delta.
- When `tasks.md` still has unchecked `- [ ]` items, archive anyway and list them in your response. Do not tick them.

### 2. Sync delta specs into `openspec/specs/`

Process the changes in the listed order. For each delta `openspec/changes/<name>/specs/<capability>/spec.md`, update the main spec `openspec/specs/<capability>/spec.md`.

A delta has these optional sections: `## Purpose`, `## ADDED Requirements`, `## MODIFIED Requirements`, `## REMOVED Requirements` and `## RENAMED Requirements`. A RENAMED entry has a `- FROM:` and a `- TO:` line, each with a `### Requirement:` header.

When the main spec does not exist, create it in this form:

```markdown
# <capability> Specification

## Purpose

<the delta's Purpose, copied verbatim>

## Requirements

### Requirement: <name>
<requirement text>

#### Scenario: <name>
- **WHEN** ...
- **THEN** ...
```

- `<capability>` is the directory name.
- When the delta has no Purpose, write one sentence derived from `proposal.md`.
- Copy every ADDED requirement with its scenarios, verbatim and in order. Treat MODIFIED as ADDED, ignore REMOVED and RENAMED, and mention this in your response.

When the main spec exists, edit it in place. Keep its title, its Purpose and every requirement that the delta does not touch, in their order:

- RENAMED: change only the header from the FROM name to the TO name. Apply renames first.
- ADDED: append the requirement to `## Requirements`. Replace an existing requirement with the same name instead of duplicating it.
- MODIFIED: replace the whole requirement block, up to the next `### Requirement:` header, with the delta's version.
- REMOVED: delete the whole requirement block.
- Match requirement names exactly, ignoring surrounding whitespace. When a target is missing, stop and report failure with the requirement name.

Check each spec you created or edited:

- the first line is `# <capability> Specification`;
- it has exactly one `## Purpose` and one `## Requirements` heading;
- no delta headers remain;
- every requirement has at least one scenario, and no name appears twice.

### 3. Move each change into the archive

- Move `openspec/changes/<name>` to `openspec/changes/archive/<date>-<name>`, where `<date>` is the date in the prompt in `YYYY-MM-DD` form.
- When the destination exists, stop and report failure.
- Do not edit the archived files after the move.
- Afterwards `openspec/changes/` contains only `archive/` and the changes that were not in the list.

### 4. Check and report

- Do not run repository build, test or lint checks. The archive changes only OpenSpec documents.
- Check your own edits instead: every edited spec passes the checks in step 2, every listed change that you did not skip is under `openspec/changes/archive/`, and no file outside `openspec/` changed.
- When one of these checks fails, report failure and name the file.
- List every affected file, including both paths of each move.
- Return the response in the format that the prompt requires. Name each synced spec, each archived directory, each skipped change and each unchecked task.
