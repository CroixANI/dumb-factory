# repo-onboarding-init Specification

## Purpose

Allow a configured factory to use embedded skills with optional local overrides and no repository scaffolding. Allow maintainers to select approved coder settings per issue. Let the operator declare the repository's setup and check commands, and let the host run the checks before publication.

## Requirements

### Requirement: Zero repository footprint during onboarding
The factory SHALL start with valid user configuration and host tools without requiring an initialization command, installed skills, OpenSpec or a repository workflow file.

#### Scenario: First and subsequent launches
- **WHEN** a configured factory starts twice in succession against a repository without factory assets
- **THEN** both launches use built-in defaults without installing files, changing GitHub templates or provisioning labels during setup

### Requirement: Predictable skill resolution
The host SHALL prefer explicit configured paths, then `.dumb-factory/skills/<name>.md`, then `.agents/skills/<name>/SKILL.md`, then the embedded instruction.

#### Scenario: Local customization
- **WHEN** both implicit repository candidates exist and no explicit path is set
- **THEN** the dedicated factory override wins and the selected source is logged

#### Scenario: Legacy or embedded fallback
- **WHEN** no dedicated override or explicit path exists
- **THEN** the existing agent skill is used if present and otherwise the host loads the embedded Markdown directly

#### Scenario: Broken override
- **WHEN** an explicit file is missing or a selected override is unreadable, empty or escapes the trusted repository root
- **THEN** resolution fails before invoking the corresponding harness with a diagnostic identifying the path

### Requirement: Worker role bindings
The factory SHALL preserve configured harness settings and separate skill instructions from host-controlled response contracts and permissions.

#### Scenario: Different workers and procedures
- **WHEN** Claude implements an issue, Antigravity reviews it and Claude resolves findings
- **THEN** each invocation receives its role settings, stage instructions and matching output contract while review remains read-only

#### Scenario: Optional procedures
- **WHEN** review and archival are disabled
- **THEN** the host can implement an issue without resolving review or archive instructions

### Requirement: Optional issue labels for coder model and effort
The host SHALL support independent `model:<name>` and `effort:<level>` GitHub issue labels when a local allowlist is configured. It SHALL restrict overrides to approved pairs for the configured coder provider and preserve all other worker settings.

#### Scenario: Existing configuration or unlabeled issue
- **WHEN** label overrides are disabled or neither label is present
- **THEN** the coder uses its configured defaults, including any omitted CLI options, and unrelated labels have no effect on model or effort

#### Scenario: Only one field changes
- **WHEN** the default is `sonnet` with `high` effort and an issue requests only `effort:medium` or only `model:opus`
- **THEN** the respective approved result is `sonnet` with `medium` effort or `opus` with `high` effort

#### Scenario: Two slots and subsequent attempts
- **WHEN** one issue requests an approved `model:haiku` and `effort:low` while a second issue has no overrides
- **THEN** the first assignment retains that pair across implementation, retries, quota recovery, review fixes and conflict repairs even if labels change mid-run
- **AND** the second issue, reviewer and archive worker retain their own settings
- **AND** telemetry and the dashboard show each attempt's effective model and effort, identifying CLI defaults when unspecified

#### Scenario: Invalid request
- **WHEN** overrides are enabled and a field has multiple distinct values, an empty or unknown value, or the resolved pair is disallowed
- **THEN** the host skips that issue before coder invocation, identifies the issue and invalid setting, and continues processing other eligible work
- **AND** corrected labels can take effect on a subsequent selection

### Requirement: Declared repository commands
The factory SHALL accept an optional `repository` block in its configuration. `setup_commands` SHALL be an array of argument arrays. `checks` SHALL be an array of objects with a `name` and an argument array `run`. `check_timeout` SHALL limit each setup command and each check separately, in whole seconds from 1 through 86400. The host SHALL start each program directly.

#### Scenario: Valid block
- **WHEN** the configuration declares the setup command `["npm", "ci"]`, a check named `test` with `run` set to `["npm", "test"]` and no `check_timeout`
- **THEN** the host uses these argument arrays unchanged, with a limit of 600 seconds for the setup command and 600 seconds for the check
- **AND** `check_timeout` of zero has the same effect as its omission

#### Scenario: Invalid block
- **WHEN** the block has an empty argument array, an empty program, an empty check name, duplicate check names, or a `check_timeout` that is negative, fractional or above 86400
- **THEN** loading fails with an error that names the field, and startup, `resume` and `archive` stop before any command runs

#### Scenario: Refused check programs
- **WHEN** the program of a check is `git`, `gh`, `/usr/bin/git`, `Git.exe` or `C:\tools\GH.EXE` on any platform
- **THEN** loading fails, because the name without directory, letter case and a final `.exe` is `git` or `gh`
- **AND** a check program that contains whitespace, a control character, a comma, a parenthesis or `*` is refused too

#### Scenario: Setup in a new worktree
- **WHEN** setup commands are configured and the host prepares a worktree for issue work, including resume and repair of a published PR
- **THEN** the host runs them in order, once in that worktree, before any agent or check starts there
- **AND** the first failure or exceeded time limit ends the attempt before an agent launch

#### Scenario: Coder permissions and prompt
- **WHEN** checks are configured and the Claude coder starts
- **THEN** its allowed commands include the program of each check with any arguments and no other build tool
- **AND** the denied direct Git commands stay denied
- **AND** the prompt for issue work lists the checks by name and command

#### Scenario: A launcher as a check program
- **WHEN** a check starts a program such as `env`, `sh`, `npx` or `make`
- **THEN** the factory accepts it and allows that program with any arguments
- **AND** the documentation states that a launcher can start other programs, including `git` and `gh`, and that the rules are not a sandbox

#### Scenario: No commands configured
- **WHEN** the configuration has no repository commands
- **THEN** the factory starts, runs no setup and no host checks, and logs that no checks are declared

### Requirement: Operator-selected command source
The factory SHALL take repository commands only from the configuration file selected at launch and SHALL read it once per process, as it is on disk at that moment. It SHALL refuse a configuration that declares commands when its path, after links are resolved, is inside a task worktree that the factory manages or any other linked worktree of the repository.

#### Scenario: The configuration changes during a run
- **WHEN** the configuration file is edited, or a pull request that changes it is under review or merges, while the factory runs
- **THEN** the current run keeps the commands that it read at startup

#### Scenario: Configuration inside the main checkout
- **WHEN** the selected configuration path resolves inside the main checkout of the repository and outside every linked worktree
- **THEN** the factory accepts it and uses its commands as the file stands at startup, whatever branch is checked out
- **AND** a merged change to its commands takes effect at the next start that reads the updated file
- **AND** the documentation tells the maintainer to review such a change as code that runs on the host, and states that a start from a main checkout switched to a pull request branch runs the commands of that branch

#### Scenario: Configuration inside a linked worktree
- **WHEN** the selected configuration declares a command and its path resolves inside a task worktree or another linked worktree of the repository, including one inside the main checkout
- **THEN** startup, `resume` and `archive` stop with an error that names the path, before any command runs

### Requirement: Verified state before host commands
Immediately before setup and before each run of the checks, the host SHALL confirm the identity of the checkout, the expected commit and, for PUBLIC and INTERNAL repositories, the current approval of the issue that an agent launch requires. If one of them cannot be confirmed, the host SHALL run no command and SHALL NOT publish or push.

#### Scenario: Approval revoked before recovery
- **WHEN** explicit resume, a Ready PR repair or an idle repair after a restart prepares a worktree and the approval of the issue was revoked
- **THEN** the host runs no setup command, no check and no agent

#### Scenario: Head changed before recovery
- **WHEN** the prepared branch is not at the expected commit
- **THEN** the host runs no setup command and applies the existing stop rules for a changed head

#### Scenario: Approval revoked during the coder turn
- **WHEN** the approval is revoked after the coder started and before the checks run
- **THEN** the host runs no check, withholds the publication or push and keeps the commits on their local branch

#### Scenario: Detached checkout
- **WHEN** the HEAD of the registered worktree is detached
- **THEN** the host accepts it only for a new issue at the expected base commit, or for the recheck of a preserved fix at its exact SHA

### Requirement: Approval before a recovered push
On recovery paths in PUBLIC and INTERNAL repositories, the host SHALL read the approval of the issue again after the checks pass and before it pushes a conflict repair or a CI fix. Without a current approval it SHALL NOT push.

#### Scenario: Approval revoked during a passing check
- **WHEN** a Ready PR repair or an idle repair after a restart runs the checks on a conflict repair or a CI fix, the approval is revoked meanwhile and every check passes
- **THEN** the host pushes nothing and keeps the commits on their local branch

### Requirement: Files left by repository commands
When repository commands are declared, ignored files SHALL NOT count as uncommitted work in checkout verification, coder sessions, the abort of an untouched merge or worktree release. Any other change that a setup command or a check leaves SHALL stop the step with an error that names the paths. Other uncommitted edits, unfinished Git operations and unpublished commits SHALL keep their existing protection.

#### Scenario: Ignored dependencies on resume and repair
- **WHEN** setup leaves an ignored `node_modules` directory in the worktree of a resumed review, a resumed fix or a Ready PR repair
- **THEN** the review, fix or repair passes its clean checks and the host removes the worktree at the end

#### Scenario: A command leaves a file that Git does not ignore
- **WHEN** a setup command or a check creates a file that Git does not ignore or changes a tracked file, with any exit code
- **THEN** the step stops with an error that names the paths
- **AND** no agent or check repair starts and nothing is published or pushed

#### Scenario: Unrelated edits
- **WHEN** a worktree with ignored command output also holds a modified, staged or untracked file that Git does not ignore
- **THEN** the host retains the worktree under the existing rules

#### Scenario: No declared commands
- **WHEN** the configuration has no repository commands and a verified branch worktree holds ignored files
- **THEN** they count as uncommitted work as before

### Requirement: Host checks before publication
For issue work the host SHALL run the declared checks in order on the committed head before it publishes the pull request and before it pushes a review fix, a CI fix or a conflict repair to it. The write SHALL name the exact SHA on which every check passed. The host SHALL retry a check blocked by a temporary process start error or a busy golangci-lint lock at most twice without a coder turn. Other check failures SHALL start a check repair by the coder, at most twice for each publication or push.

#### Scenario: Checks pass
- **WHEN** every check exits with code zero within its time limit
- **THEN** publication or push continues with the same head
- **AND** a head that differs from the checked SHA is not published or pushed

#### Scenario: A check is temporarily blocked
- **WHEN** a check cannot start with `EAGAIN` or `ETXTBSY`, or `golangci-lint run` exits with code 3 and reports only lock contention
- **THEN** the host retries only that check after 1 second and again after 5 seconds if still blocked
- **AND** before each retry it verifies the worktree, the same head and any required approval
- **AND** shutdown stops retries
- **AND** if both retries are blocked, the host withholds the write without spending a check repair

#### Scenario: A check fails
- **WHEN** a check exits with another failure or exceeds its time limit
- **THEN** the host starts a check repair with the check name and the end of its output and runs all checks again on the new head

#### Scenario: Repairs are spent
- **WHEN** a check still fails after two check repairs
- **THEN** the host withholds the publication or push, keeps the commits on their local branch and reports the failed check

#### Scenario: Repaired head before publication
- **WHEN** a check repair changes the head of an unpublished branch
- **THEN** the host verifies mergeability again before publication
- **AND** a conflict merge that follows is checked within the same budget of two check repairs

#### Scenario: Check failure after a conflict merge
- **WHEN** a check fails on the commit of a conflict merge
- **THEN** each check repair follows the conflict merge limits in [multi-harness coder](../multi-harness-coder/spec.md) and does not use the conflict repair budget

#### Scenario: Check failure after a CI fix
- **WHEN** a check fails on a CI fix
- **THEN** its check repairs do not use another CI attempt
- **AND** if both are spent, nothing is pushed, the current CI attempt fails and stays counted, and recovery stops with a reason that names the check

### Requirement: Archives outside repository commands
The host SHALL run no setup command and no check for milestone and Feature archive pull requests, including their later repairs. Archive prompts SHALL NOT list the checks.

#### Scenario: Archive pull requests
- **WHEN** the host publishes a milestone or Feature archive, or repairs a milestone archive pull request, with repository commands configured
- **THEN** it runs no setup command and no check, and existing archive verification and repair restrictions stay unchanged

### Requirement: Check evidence for a preserved fix
Before explicit resume pushes a preserved fix, the host SHALL have a passing result that names the exact fix SHA and the currently declared checks. The host SHALL save that result in the durable review record when the checks pass.

#### Scenario: Restart before dispatch
- **WHEN** a resumed fix passed its checks and was preserved, and the process stopped before the push was dispatched
- **THEN** the next resume accepts the saved result for the same SHA and checks and pushes that SHA without another check run

#### Scenario: Record without a usable result
- **WHEN** a record has no result, or its result names another SHA or other checks
- **THEN** the host runs setup and the checks before dispatch in a registered worktree, detached at the exact preserved SHA
- **AND** that worktree does not hold the local branch, so the branch stays free for dispatch
- **AND** a failure withholds the push, starts no check repair and keeps the record and the preserved ref

#### Scenario: The push already landed
- **WHEN** the push of the preserved fix was dispatched and its outcome is uncertain
- **THEN** the host settles it by readback and neither runs the checks nor pushes again

### Requirement: Checks during shutdown and quota pauses
The host SHALL start no setup command and no check repair after the first shutdown signal. It SHALL treat an exceeded time limit as a failed check and a forced cancellation as neither a pass nor a failure. A quota pause SHALL NOT use a check repair.

#### Scenario: A check fails after the first signal
- **WHEN** the first signal arrives before or during the checks of a finished turn and a check fails
- **THEN** no check repair starts, the work is not published or pushed and the log names the check and the local branch
- **AND** if every check passes instead, the result is delivered under the existing shutdown rules

#### Scenario: First signal during setup
- **WHEN** the first signal arrives while a setup command runs
- **THEN** the host stops the command and starts no agent, and the stop is not reported as a setup failure

#### Scenario: Forced cancellation
- **WHEN** a second signal cancels a running check
- **THEN** the host records it as canceled, uses no check repair and publishes nothing

#### Scenario: Quota pause during a check repair
- **WHEN** the provider reaches its quota during the first check repair in continuous mode
- **THEN** the host waits, verifies the state again and retries that repair with the budget of two unchanged

#### Scenario: Quota exhaustion in a single batch
- **WHEN** the provider is exhausted during a check repair under `--once`
- **THEN** the host does not wait, withholds the work and reports it under the existing `--once` rules
