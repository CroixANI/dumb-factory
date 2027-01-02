# Design

## Context

A factory reads its configuration once. The scheduler, delivery, the quota gate and the dashboard keep values from it. [Resume admission](../../specs/pr-review-resume/spec.md) already sends local requests to the owner of a repository through a private mailbox that is bound to the owner's generation. [Quota pauses](../../specs/harness-rate-limit-pause/spec.md) are kept per provider and shared by slots and roles.

## Goals / Non-Goals

Change either role without a restart. Keep running work, budgets, authorization and delivery evidence. Keep each factory independent.

Out of scope: fallback agents, automatic switches, persistent overrides, live changes to slots, skills, rounds, checks or label pairs, remote control through the dashboard or the hub, and [headless Codex quota detection](https://github.com/CroixANI/dumb-factory/issues/798).

Background limit reads and recorded tool versions keep the providers and programs of the startup configuration. A switch changes neither.

## Decisions

### Two layers of settings

The owner process holds the accepted file settings and the current settings of both roles. The startup `Config` stays unchanged. Each role has exactly five live fields: provider, binary, transport, model and effort. Role enablement, skills and `max_rounds` are not part of the live type, so no request can change them.

| Action | Accepted settings | Current settings |
| --- | --- | --- |
| Switch one role | unchanged | the named fields of that role change |
| Reset one role | unchanged | that role equals the accepted settings |
| Reload | both roles from the file | equal to the accepted settings |
| Restart | from the file | equal to the accepted settings |

A role is temporary when its current settings differ from its accepted settings. Settings are compared after defaults and aliases are resolved: `agy` equals `antigravity`, an omitted transport equals `headless`, and an omitted binary equals the default program. A switch back to the accepted values therefore removes the mark without a reset.

Every change is checked in full before it replaces anything. Readers receive a copy with a revision number. A request without effect keeps the revision.

### Provider changes start from defaults

A model, effort, binary or transport of one provider has no meaning for another. When the provider changes, all four return to the defaults of the new provider, and then the other fields of the same request apply. A request that names the current provider, also by alias, keeps the other fields. An empty value for a field other than the provider selects its default.

Switching back with `--provider` also starts from defaults. `--reset` is the way to restore the file settings of that role.

### Programs come from the operator's file

The factory starts the configured binary with the operator's account. A request could come from a repository check or from an agent that escaped its restrictions. The owner therefore accepts a binary in a switch only in two cases:

- It is the default program of the provider, such as `codex`, found through `PATH`.
- The accepted file settings of either role name it for the same provider.

To use another program, the operator edits the startup file and runs `reload`. After a switch or a reload, the program of each changed role is a bare name or an absolute path. This also applies to a program that the accepted settings name. A relative path would resolve inside a worktree, where repository content decides what runs.

A startup file can still name a relative path, as today. A switch that would keep or select it is refused, even if it changes only another field. The operator can select the default program in the same switch or correct the file and reload. A reset restores the accepted value.

Reload reads only the path that the owner fixed as an absolute path at startup. It repeats the startup checks of that file and always refuses a file inside a linked worktree, because agents write there. A request carries no path to a configuration file and no command line.

Issue text, labels, comments, repository files and agent output never create a request. The commands trust every process that can write to the operator's private state directory, as `resume` does. They are not a security boundary against such a process.

### Requests go to the repository owner

Use a private control directory next to the resume mailbox with the same protections: a fresh generation per owner, a random request ID, the repository, a 30-second deadline, strict bounded JSON and atomic publication. Keep the resume format and its clients unchanged.

- The owner handles requests one at a time in a loop that needs no slot. Full slots, idle work and quota waits do not delay it. The last accepted request wins.
- The owner validates the request again. The CLI check is only for early messages.
- The reply is `applied`, `unchanged` or `refused` with a reason. Without a valid reply in time the result is `unconfirmed`.
- The owner applies a request ID once. It ignores a request with another generation or repository, or past its deadline.
- A switch names target values, not steps. After `unconfirmed` the operator can compare all five settings in `agents` and send the same command again.
- The owner publishes its effective settings with its generation after each accepted change. `agents` reads this record. It sends no request and needs no current checkout.

A factory that runs `--once`, foreground `resume` or is stopping accepts no changes. A command never starts a factory and never takes the repository lock to do the work itself.

### One factory per command

`--repo OWNER/REPO` selects the factory. Without it, `switch` and `reload` use the GitHub `origin` of the current checkout. If there is none, they fail and name `--repo` and `agents`. They do not read the default configuration to find a repository, and they do not choose the only running factory. `--config` together with these commands is a usage error, since the owner already knows its file.

`agents` without `--repo` lists all running continuous factories. An owner counts as running when it holds its repository lock and its record belongs to its current generation. To show this, the owner holds a second lock in the control directory, only while it holds the repository lock and accepts requests. Readers test the second lock in shared mode, so a check cannot make a starting factory lose its repository lock. `--once` and foreground `resume` never take it, so an old record does not make them appear in the list.

Each role line of `agents` shows the provider, model, effort, binary and transport. Without the last two, an unconfirmed change of only the binary or transport of a temporary role would be invisible. The dashboard row keeps its format and gains only the suffix.

Example with two factories, where the first started with `--config ~/factory/web.json` and the second with the default file:

```text
$ dumb-factory switch reviewer --repo acme/web --provider codex --model gpt-6.3-astra --effort high
$ dumb-factory agents
acme/web
  Coder     claude · opus · high · binary claude · transport headless
  Reviewer  codex · gpt-6.3-astra · high · binary codex · transport headless (temporary)
acme/api
  Coder     codex · CLI default · CLI default · binary codex · transport headless
  Reviewer  Disabled
```

Exit codes follow `resume`: 0 for a confirmed result, including `unchanged`, 1 for a refusal, a missing factory or an unconfirmed result, and 2 for wrong arguments.

### Reload applies agent settings only

Reload validates the whole file as at startup, and both roles, before it changes anything. It refuses another repository and a change that enables or disables the reviewer. Other changed fields, such as slots, skills, rounds, checks and label pairs, keep their running values. The reply names them as needing a restart, so the operator does not assume that they apply.

### An attempt takes its settings at admission

Resolve the settings, obtain quota admission for their provider and model, and check the revision again directly before launch. If the revision changed for that role, release the admission and resolve again. From launch on, the attempt keeps its copy for validation, commit attribution, labels and telemetry.

| State of the work | Effect of a change |
| --- | --- |
| Attempt is running | It finishes with its settings. Its result counts as usual. |
| Attempt waits for a quota | It wakes, checks its state again and uses the current settings. |
| Attempt was interrupted by a quota | The same step and round continue as a fresh attempt if the [edits can move](#partial-edits-need-both-transports). Otherwise the work stops for the operator. |
| Result was accepted or an external write is pending | The step is not repeated. The existing readback rules apply. |
| Result arrives from an invalidated attempt | It is discarded, as today. It cannot replace the newer attempt. |

Before a waiting attempt starts, run the existing checks for the issue, the PR head, holds, authorization, the worktree and the accepted edit set. A switch grants no exception. A review that waits for a quota uses no round.

### Sessions do not move between settings

An Antigravity ACP coder keeps a live session across fixes. When any setting of the coder changes, the host closes that session while it is idle and starts a fresh attempt from verified evidence. Any later retained transport follows the same rule.

### Partial edits need both transports

An interrupted attempt can leave edits, an unfinished Git operation or a created branch. A fresh attempt takes over this checkout only if the interrupted transport allows the handoff and the new transport can adopt the checkout as it is.

| Interrupted | New | Checkout with partial work |
| --- | --- | --- |
| headless | headless | A fresh process continues with the existing retry prompt after the existing checkout checks. |
| headless | Antigravity ACP | The work stops for the operator. An ACP coder starts only from a clean checkout, and new implementation work also needs a detached HEAD. |
| Antigravity ACP | any | The work stops for the operator, as the ACP contract requires for uncertain edits. |

The host checks this before quota admission, so a refused handoff uses no attempt, round, repair or early attempt. When it stops, it starts no coder, leaves the checkout unchanged, reports its path and the reason, and keeps it through cleanup and shutdown. It does not clean, commit, stash or move edits to satisfy the new transport, and it does not use another transport instead. A later switch does not restart the stopped work. The operator inspects the checkout and uses the existing recovery procedure.

A checkout without partial work that passes the checks of the new transport continues with a fresh attempt.

Archive, CI and conflict work uses the current coder within its present transport limits. An Antigravity coder with `acp` keeps the headless path for archives.

### Issue labels stay approved

`coder_label_pairs` approves model and effort for the coder provider of the startup file. The list is not live.

- An assignment whose settings came from a label keeps all five values until it ends. A switch does not move it, and it keeps waiting for its own provider.
- A new labelled issue combines its labels with the current coder settings and needs an approved pair. If the current provider is not the one of the startup file, the factory skips the issue with a reason. It never ignores the label.
- An issue without these labels follows the current settings.

Moving a labelled assignment would replace a maintainer's explicit choice with a value that nobody approved. The cost is that such an issue can wait longer.

### One early attempt after a model change

Quota windows can differ by model, but a pause covers a provider. An accepted change of the effective model of a role on the same paused provider creates one grant. It names the provider, the pause, the role and the model. Switch, reset and reload are treated alike.

- No grant is created for an unchanged model, a change of other fields only, a change to a paused provider from another one, a change to the CLI default, or a model that already hit the quota in this pause.
- A newer change of the provider or model of that role removes an unused grant and can create a new one under these rules. The end of the pause also removes it.
- A change of only effort, binary or transport keeps the unused grant for the same role, provider, pause and model. It creates no second grant, also after the grant was used. The attempt uses the settings that are current at its launch.
- The next eligible attempt of that role takes the grant. The factory starts no synthetic call. If the attempt ends before the provider call, the grant returns.
- A provider has at most one probe at a time, early or ordinary. After the deadline the ordinary recovery probe has priority over an unused grant.

After success, attempts with that model can run during the pause. Other models still wait for the deadline. After a quota failure the pause and its deadline stay. The model waits for the later of that deadline and its own reported reset. Any other failure uses the grant and changes nothing in the pause. Results count for the model of their attempt, so a late result of the former model cannot use or clear a grant.

An ACP session can resolve the selected name to another model. Just before the prompt, the factory checks the model that the session reports. If this model is exhausted or not admitted by the pause, the factory sends no prompt and the selected name waits with it. The factory keeps the verified model for each binary and name, so the same name can mean another model on another binary. If only the reset of a former pause blocks the model, the early attempt stays unused and waits for that reset.

The scheduler uses the current coder to decide whether it can dispatch. An issue or a Ready PR repair with a pinned coder also waits for its own call, without a slot. The change signal is raised after the new settings and the grant are stored, so a waiting worker cannot miss it.

### Status in the existing row

Publish both roles with their temporary mark through the single telemetry writer and refresh the existing Coder and Reviewer row. `(temporary)` stands at the end of the settings of the changed role only. History keeps the settings recorded for each attempt.

## Risks / Trade-offs

- A new program needs a file edit and a reload. This is slower than a flag, and it keeps requests from starting arbitrary programs.
- An early attempt can fail at once. It costs one attempt and does not extend the pause.
- A long early attempt delays the ordinary recovery probe of the provider. Two probes at once would weaken the protection of the pause.
- A switch does not check that the account can use a model. The next attempt reports the error, and the existing failure rules apply.

## Migration Plan

Existing configuration files need no change. Task [#800](https://github.com/CroixANI/dumb-factory/issues/800) adds the settings model without a caller. Each mutation becomes available only with the task that makes its workers honor it: reviewer changes with [#802](https://github.com/CroixANI/dumb-factory/issues/802), coder changes and reload with [#803](https://github.com/CroixANI/dumb-factory/issues/803). Operator documentation describes the commands when they ship. To go back, restart the factory.
