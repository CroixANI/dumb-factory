# Spec Delta

## ADDED Requirements

### Requirement: Live settings of each role
A running continuous factory SHALL keep the last accepted file settings and the current settings of the coder and the reviewer. An operator SHALL be able to change only provider, binary, transport, model and effort. Role enablement, skills, review rounds, repository commands, label pairs, slots and all other settings SHALL keep their startup values. A change SHALL NOT write a file.

#### Scenario: Change of one role
- **WHEN** the operator changes the reviewer
- **THEN** the coder keeps its settings, including an earlier temporary change

#### Scenario: Reset of one role
- **WHEN** both roles are temporary and the operator resets the reviewer
- **THEN** the reviewer returns to the last accepted file settings and the coder stays temporary

#### Scenario: Restart
- **WHEN** the factory restarts after a switch
- **THEN** both roles use the settings of the startup file

#### Scenario: Disabled reviewer
- **WHEN** the startup file has no reviewer and the operator switches or resets the reviewer
- **THEN** the factory refuses the request, and automated review stays disabled

### Requirement: Temporary mark
A role SHALL count as temporary only while its effective settings differ from its accepted file settings. The comparison SHALL use resolved defaults and provider aliases.

#### Scenario: Return to the file values
- **WHEN** the operator switches a role back to the values of the accepted file
- **THEN** the role is no longer temporary, without a reset

#### Scenario: Request without effect
- **WHEN** a request names the settings that already apply, for example `agy` for `antigravity`
- **THEN** the factory reports that nothing changed, wakes no work and permits no early attempt

### Requirement: Provider transitions
A change of the provider SHALL first set binary, transport, model and effort of that role to the defaults of the new provider and then apply the other fields of the request. A request that keeps the provider SHALL keep every field it does not name.

#### Scenario: Provider only
- **WHEN** an Antigravity reviewer with `acp`, a model and an effort is switched with `--provider codex` only
- **THEN** the reviewer uses `codex` headless with the CLI defaults for model and effort

#### Scenario: Unsupported combination
- **WHEN** a request combines Codex with `acp`, or names an unknown provider or transport
- **THEN** the factory refuses the whole request and keeps the settings of both roles

### Requirement: Accepted programs
A switch SHALL accept a binary only if it is the default program of the effective provider or the accepted file settings of a role name it for that provider. After a switch or a reload, the binary of each changed role SHALL be a program name or an absolute path, also when the accepted file settings name it. A refusal SHALL leave both roles unchanged. Issue content, labels, comments, repository files and agent output SHALL NOT change live settings.

#### Scenario: Unknown program
- **WHEN** a switch names a program that the accepted file does not contain
- **THEN** the factory refuses it, starts nothing and points to the startup file and `reload`

#### Scenario: Program inside the repository
- **WHEN** a reloaded file names the relative path `tools/codex`
- **THEN** the factory refuses the reload and keeps all settings

#### Scenario: Relative program borrowed from the startup file
- **WHEN** the startup coder uses `tools/claude` and the operator switches the reviewer to Claude with that binary
- **THEN** the factory refuses the switch and keeps the settings of both roles

### Requirement: Atomic reload
`dumb-factory reload` SHALL make the owner read the file it was started with. The owner SHALL validate the complete file and both roles first, then replace the accepted and current settings of both roles together. It SHALL refuse a file for another repository, a file inside a linked worktree and a change that enables or disables the reviewer. It SHALL report other changed settings as needing a restart.

#### Scenario: Successful reload
- **WHEN** both roles are temporary and the startup file is valid
- **THEN** both roles use the settings of the file and no role is temporary

#### Scenario: One invalid role
- **WHEN** the file has a valid new coder and an invalid reviewer
- **THEN** the reload fails, and the accepted settings and temporary changes of both roles stay as they were

#### Scenario: Other settings changed
- **WHEN** the file also changes `slots` and `max_rounds`
- **THEN** the agent settings apply, the running slots and rounds stay, and the reply names both fields

#### Scenario: Missing or unreadable file
- **WHEN** the startup file was removed or cannot be parsed
- **THEN** the reload fails without starting setup and the factory continues with its settings

### Requirement: Factory selection
The commands SHALL identify a running continuous factory by its GitHub repository in the local user state directory. `--repo OWNER/REPO` SHALL work from any directory. Without it, `switch` and `reload` SHALL use the GitHub origin of the current checkout or fail with guidance. They SHALL NOT select a factory by the default configuration, a process ID, a port or the number of running factories. `--config` with these commands SHALL be a usage error.

#### Scenario: Two factories with different startup files
- **WHEN** one factory runs with a custom `--config`, another with the default file, and the operator switches the first with `--repo` from an unrelated directory
- **THEN** only the first factory changes, and a later reload of each factory reads its own file

#### Scenario: No repository
- **WHEN** `switch` runs outside a GitHub checkout without `--repo` while exactly one factory is running
- **THEN** the command fails, names `--repo` and `agents`, and changes nothing

#### Scenario: Factory not running
- **WHEN** the selected repository has no running continuous factory
- **THEN** the command reports this with exit code 1 and starts no factory

### Requirement: List of running factories
`dumb-factory agents` SHALL list the running continuous factories with the effective provider, model, effort, binary and transport of each role. `--repo` SHALL limit the list to one repository. The settings of a temporary role SHALL end with `(temporary)`.

#### Scenario: Several factories
- **WHEN** two factories run and only the reviewer of the first is temporary
- **THEN** the list shows both repositories, and only that reviewer line ends with `(temporary)`

#### Scenario: Check of an unconfirmed switch
- **WHEN** a switch that changes only the binary or transport of an already temporary role ends as `unconfirmed`
- **THEN** the role line of `agents` shows the binary and transport in effect, so the operator can tell whether the change applied

#### Scenario: Stopped factory
- **WHEN** a factory stopped or crashed and left files in the state directory
- **THEN** the list does not show it

### Requirement: Confirmed local requests
The owner SHALL validate and apply requests one at a time, independently of slots, idle work and quota waits. A request SHALL be bound to the repository, the generation of the owner, a unique ID and a deadline of 30 seconds. The command SHALL report whether the request was applied, unchanged, refused or unconfirmed. Exit code 0 SHALL mean applied or unchanged, 1 refused or unconfirmed, and 2 invalid arguments.

#### Scenario: All slots are occupied
- **WHEN** every slot is busy or waits for a quota
- **THEN** the owner still answers the request without using a slot

#### Scenario: Stale owner
- **WHEN** the owner that a request names has exited and a new owner runs the same repository
- **THEN** the new owner does not apply the request

#### Scenario: Lost reply
- **WHEN** no valid reply arrives before the deadline
- **THEN** the command reports `unconfirmed` and does not claim that the settings stayed unchanged
- **AND** the operator can repeat the same switch without a second effect

#### Scenario: Duplicate or late request
- **WHEN** the owner sees a request ID again or a request after its deadline
- **THEN** it does not apply the request

#### Scenario: Owner does not accept changes
- **WHEN** the owner runs with `--once`, runs a foreground resume or is stopping
- **THEN** the command is refused and the run continues unchanged

### Requirement: Settings of an attempt
In continuous mode each new attempt of a role SHALL use the settings that are current at its launch. A running attempt SHALL keep its settings through validation, attribution and telemetry. The host SHALL NOT repeat an accepted result or a completed external write because of a change.

#### Scenario: Switch during a review
- **WHEN** the operator switches the reviewer while a review runs and that review then returns a valid verdict
- **THEN** the verdict counts for its round under the former reviewer, and the next review uses the new one

#### Scenario: Switch between admission and launch
- **WHEN** the settings of the role change after quota admission and before the program starts
- **THEN** the host releases the admission and resolves the settings again before it launches one attempt

#### Scenario: Old result after a switch
- **WHEN** a result of an interrupted attempt arrives after its replacement started
- **THEN** the host discards it, and it changes neither the round, the branch nor the recorded settings of the replacement

#### Scenario: Attribution after a switch
- **WHEN** a fix by Codex follows an implementation by Claude
- **THEN** each attempt and commit names the provider that did the work

### Requirement: Safe continuation after a change
Waiting work SHALL wake after a change of its role and continue the same step with the current settings. It SHALL first repeat the existing checks of issue, PR state, head, holds, authorization and worktree. It SHALL keep the review round and repair budgets.

#### Scenario: Review waits for a quota
- **WHEN** a review waits for Claude and the operator switches the reviewer to an available Codex
- **THEN** the same round starts with Codex without waiting for the Claude deadline

#### Scenario: PR changed during the wait
- **WHEN** the PR was closed or its head moved before the switch
- **THEN** the host starts no review, fix or promotion for the old state

#### Scenario: Live coder session
- **WHEN** any coder setting changes while an Antigravity ACP session is idle between turns
- **THEN** the host closes the session and starts a fresh attempt only from verified evidence

### Requirement: Transfer of partial edits
A fresh attempt SHALL take over a checkout with partial work only if the interrupted transport allows the handoff and the new transport can adopt the checkout without weakening its checks. Otherwise the host SHALL start no coder, keep the checkout unchanged for operator inspection and report its path and the reason. It SHALL NOT clean, commit, stash or move the edits to make them fit.

#### Scenario: Partial edits of a headless coder
- **WHEN** a quota interrupted a headless implementation and the operator switches to an available headless provider
- **THEN** a fresh attempt continues in the same verified worktree and keeps the partial edits

#### Scenario: Partial edits and an ACP destination
- **WHEN** a quota interrupted a headless implementation after edits and the operator switches the coder to Antigravity with `acp`
- **THEN** the switch applies, but the host starts no coder in that checkout and reports the retained path for inspection
- **AND** the edits, branch and HEAD stay as they were, also after cleanup and shutdown, and no round, repair or early attempt is used

#### Scenario: Edits that need inspection
- **WHEN** the transport of the interrupted attempt requires manual inspection of its edits
- **THEN** the host keeps them for the operator and gives them to no other provider
