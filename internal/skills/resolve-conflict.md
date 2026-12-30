# Resolve a merge conflict

You are a coding agent. The factory started a merge of the base branch into the assigned branch, and the merge stopped with conflicts. The prompt after this procedure contains the original task, the branch, both commits, the limits of the repair, the project checks and the response format.

## Boundaries

- The host owns the merge. Do not start, abort or continue a merge, and do not stage, commit, switch branches or change refs.
- Do not fetch, push, open pull requests, or call GitHub.
- Edit only the files that the prompt allows. Never touch secrets, credentials or private keys.

## Procedure

1. Read the repository's own rules, such as `AGENTS.md` or `CONTRIBUTING.md`, and the original task.
2. List the unmerged files with `git diff --name-only --diff-filter=U`.
3. For each conflict, read both sides and the common ancestor. Understand what each side changed and why.
4. Resolve each conflict so that the independent changes of both sides survive. Remove every conflict marker. Do not discard one side wholesale.
5. When the combined result breaks the build or tests, make the smallest fix within the files that the prompt allows.
6. Run every project check that the prompt or the repository rules name. Remove files that the checks create.
7. List every file you resolved or changed.
8. Return the response in the format that the prompt requires.

## When to stop

Leave the merge in place and report failure when a correct resolution needs human judgment, or needs files outside the allowed set. Name the files and the reason.
