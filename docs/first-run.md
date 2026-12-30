# First run in a disposable repository

Start in a private test repository you own. Use a fresh clone with a clean
`main` branch and a GitHub `origin`. Do not point the factory at a production
queue while learning. The only command below that starts agents is the last
one in the trial.

## Install and inspect

Download the binary for your OS and CPU and `SHA256SUMS.txt` from the
[same release](https://github.com/CroixANI/dumb-factory/releases).
Compare the digest before installation. For example, on Linux x86-64, in
a directory containing one matching binary, run the following.

```sh
sha256sum --check --ignore-missing SHA256SUMS.txt
install -Dm755 dumb-factory-*-linux-amd64 "$HOME/.local/bin/dumb-factory"
export PATH="$HOME/.local/bin:$PATH"
dumb-factory --help
gh auth status
```

Confirm that the specific binary shows `OK`. On macOS use `shasum -a 256`
and on Windows use `Get-FileHash -Algorithm SHA256`. Alternatively, in the
factory source tree run `CGO_ENABLED=0 go install .` and put Go's binary
directory on your PATH.

## Prepare a trial

1. Install Git, GitHub CLI and one authenticated headless coder. Limit access
   to the test repository and set a provider budget. See [permissions](tool-setup.md).
2. In your test repository, commit a reviewed
   [workflow skill](repo-setup.md) on main. Adapt the
   [example](../.agents/skills/implement-issue/SKILL.md) to your project's
   commands and conventions. Keep its JSON result contract.
3. Create a label named `agent:ready`. Create one issue asking for a small
   README correction. Review the title and body, then apply the label manually.
   Leave all other tasks unlabelled.
4. Save the example below outside the repository as a separate configuration
   file. Replace the repository name, skill path and coder as needed.

```json
{
  "repo": "OWNER/TEST-REPO",
  "coder": "claude",
  "workflow_skill": ".agents/skills/implement-issue/SKILL.md",
  "issue_label": "agent:ready",
  "slots": 1,
  "hold_failed_issues": true,
  "auto_close_features": false,
  "auto_close_milestone": false,
  "auto_archive_openspec": false
}
```

From the test clone, verify the remote and open queue before starting.

```sh
git remote get-url origin
gh issue list --state open --label agent:ready
dumb-factory --config /absolute/path/to/trial.json --once --slots 1
```

**This is a paid-capable live run.** Expect a worktree and a PR. Inspect
the diff and CI yourself, then merge or close the PR on GitHub. The factory
can wait for that decision. The first Ctrl+C stops new work and lets a running
agent finish and publish its result, which can take until its time limit. A
second Ctrl+C stops it at once and keeps its edits in the worktree. A Draft left
by a stop waits for `dumb-factory resume --pr <number>`. Closing a PR can leave
the issue open, so remove approval before restarting. Inspect any retained
work and [run history](operations.md) before deleting the test clone,
configuration and disposable repository. Revoke test credentials when done.

## Public issue approval

Use a build containing this policy. Release 0.0.6 predates it. For public
and internal repositories the factory requires `agent:ready` in addition
to any configured label. The authenticated GitHub user must have write,
maintain or admin access and must personally apply the label. Do not assign
it in templates, triage automation or bulk imports.

The factory checks visibility during discovery and verifies the open issue,
title, body, current label and most recent grant before dispatch and each
agent invocation. A later body edit, title change, reopen or removal
invalidates approval. Remove and reapply the label after reviewing the new
content. Edits in the same second as approval are treated as ambiguous.
The most recent 100 relevant timeline events and up to 100 labels must
provide sufficient evidence. Comments cannot grant permission.

A public task that fails after an agent launch is held until restart. This is
not a monetary cap. See [failed issues](tool-setup.md#failed-issues) for
earlier failures.
Approval does not terminate an already running process. Public and internal
repositories refuse recovered conflict calls without an approved issue.
For automatic OpenSpec archives, the two local lifecycle settings authorize
a separate milestone check. Enable them only if you trust the people who
can edit release milestones and the repository's archive instructions.
See [archive authorization](tool-setup.md#archive-authorization).
Private repositories retain the optional label filter. If visibility cannot be
verified, the factory will not start the agent.
