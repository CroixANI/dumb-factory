# Design

## Context

The merge monitor compares each PR head with the head that the factory published. A different head is an external change and blocks repair. GitHub creates the update commit on the server, so its SHA is unknown when the factory asks for it.

## Goals / Non-Goals

**Goals:**
- Keep a factory PR mergeable while `main` moves, without a person, an agent or a slot.
- Keep the present protection against external changes.

**Non-Goals:**
- Accept an update that a person made with the button.
- Update a Draft, or a branch that does not have to be up to date.
- Merge the PR.
- Find out whether an approval survives the update. Issue #702 covers it.

## Decisions

### Read the rule, then compare

The factory reads the active rules of `main` and, if they are not strict, classic protection. It keeps the answer for 10 minutes for all PRs of the repository, because the rule changes rarely. If the rule cannot be read, the branch stays unchanged. Guessing would add commits and CI runs to repositories that do not need them.

Only with a strict rule does a poll add one compare request. `mergeStateStatus` was rejected as the signal: it holds one state, so a missing review can hide that the branch is behind.

### Update on the server

The factory uses the update-branch API with `expected_head_sha`. A local merge and push was rejected: it needs a worktree, and a PR without a slot has none. GitHub rejects the request if the head moved, so the update cannot overwrite an external push.

The API only accepts a request. The monitor reads the PR again before each new request and before it accepts a head. A request with an unknown result counts as one that can still land. For one minute after a request, CI and conflict recovery wait, so they do not start on a head that is about to change.

### Verify the new head

The monitor fetches the new head and checks its parents and its tree against a local `git merge-tree`. Trusting any head that appears after a request was rejected: another push can land in the same interval. A head that fails the check gets the present handling of external changes. A fetch error is not a verdict, so the monitor tries again. For a merged or closed PR it stops after three attempts, so the worker can finish.

A person can press the button while a factory request has an unknown result. The commits are then identical in content, and the factory accepts the result.

### Bound the requests

The factory sends up to three requests for one head and `main` commit, then waits 10 minutes. A rejected request uses all three, because the cause is a changed head, a conflict or missing access. The normal monitor handles the first two.

### One shared component

`branchUpdater` holds the rule and the GitHub and Git calls. The request and acceptance logic belongs to `mergeObserver`, which `mergeMonitor` and `readyPRObserver` already embed. Update state is part of the shared PR repair state. The second pull request connects the existing component and does not copy it.

## Risks / Trade-offs

- Each move of `main` can start CI on every waiting PR → GitHub requires this for a strict rule, and other repositories are not affected.
- GitHub and local Git could compute different trees for the same merge → the factory treats the head as external and leaves the PR to a person.
- Only administrators can read classic protection → the factory logs the cause once, and the documentation recommends a ruleset.

## Migration Plan

Nothing to migrate. Until the second pull request, PRs without a slot keep their present behavior.
