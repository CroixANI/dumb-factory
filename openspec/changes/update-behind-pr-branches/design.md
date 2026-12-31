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

The factory reads the active rules of `main` and, if they are not strict, classic protection. A strict ruleset without a required status check has no effect on GitHub, so it does not count. It keeps the answer for 10 minutes for all PRs of the repository, because the rule changes rarely. If the rule cannot be read, the branch stays unchanged. Guessing would add commits and CI runs to repositories that do not need them.

Only with a strict rule does a poll add one compare request. `mergeStateStatus` was rejected as the signal: it holds one state, so a missing review can hide that the branch is behind.

### Update on the server

The factory uses the update-branch API with `expected_head_sha`. A local merge and push was rejected: it needs a worktree, and a PR without a slot has none. GitHub rejects the request if the head moved, so the update cannot overwrite an external push.

A resumed PR can lose its issue to another PR while it waits. The monitor verifies the exclusive claim against the fresh PR read right before the request, and sends nothing if the claim is lost or uncertain.

The API only accepts a request. The monitor reads the PR again before each new request and before it accepts a head. A request with an unknown result counts as one that can still land. A request that GitHub rejected, or that failed before it was sent, does not. For one minute after a request that can land, CI and conflict recovery wait, so they do not start on a head that is about to change.

### Verify the new head

The monitor fetches the new head and checks its parents and its tree against a local `git merge-tree`. Trusting any head that appears after a request was rejected: another push can land in the same interval. A head that fails the check gets the present handling of external changes. A fetch error is not a verdict, so the monitor tries again. For a merged or closed PR it stops after three attempts, so the worker can finish.

Matching content does not show who made the merge, because the **Update branch** button creates the same one. The monitor therefore also reads the commit from GitHub. Its author must be the `gh` account. Its commit date must lie between the start of a request that can land and one minute after its answer, with a tolerance of 5 seconds. The date of the commit counts, not the time of the read, so an update that is seen late after an outage is still accepted. Everything else is an external change.

The author and the date alone are not evidence: both come from the commit, and GitHub finds the author by email. A person can push a local merge with matching values. GitHub signs the commits that update-branch creates with its own key, so the monitor also requires a valid signature with `wasSignedByGitHub`. GitHub does not document this for update-branch. It was confirmed on public commits that this API request created with a personal access token, for example [`3d3cd1c`](https://github.com/fclairamb/ftpserverlib/commit/3d3cd1c3ffb52e74eb7907a4990d776df0664356) from [this workflow run](https://github.com/fclairamb/ftpserverlib/actions/runs/48182081048). If GitHub reports that its signature check is unavailable or failed, there is no verdict and the monitor tries again.

GitHub offers no other mark of a request. A person who presses the button with the same account inside that interval cannot be told apart. An update that GitHub creates later than that is treated as external.

### Bound the requests

The factory sends up to three requests for one head and `main` commit, then waits 10 minutes. A rejected request uses all three, because the cause is a changed head, a conflict or missing access. The normal monitor handles the first two.

### One shared component

`branchUpdater` holds the rule and the GitHub and Git calls. The request and acceptance logic belongs to `mergeObserver`, which `mergeMonitor` and `readyPRObserver` already embed. Update state is part of the shared PR repair state. The second pull request connects the existing component and does not copy it.

## Risks / Trade-offs

- Each move of `main` can start CI on every waiting PR → GitHub requires this for a strict rule, and other repositories are not affected.
- GitHub and local Git could compute different trees for the same merge → the factory treats the head as external and leaves the PR to a person.
- GitHub could stop signing these commits → the factory treats its own updates as external and leaves the PR to a person.
- Only administrators can read classic protection → the factory logs the cause once, and the documentation recommends a ruleset.

## Migration Plan

Nothing to migrate. Until the second pull request, PRs without a slot keep their present behavior.
