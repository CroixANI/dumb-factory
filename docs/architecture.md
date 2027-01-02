# Architecture

`dumb-factory` takes issues from a GitHub queue and coordinates local agents to deliver pull requests (PRs). Run it in an existing clone of the target repository. The factory uses the host's Git, GitHub CLI (`gh`) and configured agent harnesses through their CLIs or supported protocols such as ACP. The factory requires no separate sandbox manager. A human or an external merge process controls merge.

## Architecture principles and enforcement

Run one factory per GitHub repository in the same local user state directory. Use slots for parallel work. Separate repositories can run at the same time.

The factory takes an OS lock keyed by GitHub repository identity. Clones of the same repository share the lock. A duplicate launch with an existing config reports the last recorded status and exits with code `1`. It exits before GitHub discovery and shared-state writes. The lock has local scope. See [repository ownership](operations.md#repository-ownership) and [ownership tests](../ownership_test.go).

The binary and tests use the Go standard library. The binary embeds the dashboard HTML, CSS and JavaScript. Release builds use `CGO_ENABLED=0`. See [project rules](../AGENTS.md).

On Linux, macOS and Windows the only external programs the factory may require at runtime are Git, the GitHub CLI (`gh`) and the selected agent harnesses. GitHub is the only supported forge. Use Go standard library APIs and invoke programs directly, including during recovery and in generated hooks. Never assume a shell (`sh`, Bash, PowerShell or `cmd.exe`), a service manager or other utilities are available. Project-specific build tools and the internal dependencies of installed tools belong to their respective environments.

## System Overview

The diagram shows the main execution paths and external services.

```mermaid
flowchart LR
    Config["Factory config with workers and repository commands"] --> Root["CLI and repository owner"]
    Skills["Skills: configured path, repository override or built-in"] --> Delivery
    Root --> Pool["Scheduler and slot registry"]
    Pool --> Delivery["Issue delivery and explicit resume"]
    Root -->|"Foreground resume under the lock"| Delivery
    Pool --> Release["Idle Feature and Milestone reconciliation"]
    Release --> Delivery
    Delivery --> Git["Git and disposable worktrees"]
    Delivery -->|"Setup and checks of issue work"| Commands["Declared repository commands"]
    Delivery -->|"Issue implementation and review fixes"| Coder["Headless coder or issue-scoped Antigravity ACP session"]
    Delivery -->|"Independent review"| Reviewer["Headless reviewer or read-only Antigravity ACP session"]
    Delivery -->|"Archive and repairs"| Headless["Headless coder invocation"]
    Pool --> GH["GitHub via gh"]
    Delivery --> GH
    Release --> GH
    Release -->|"Check archive content on main"| Git
    Delivery --> Store["Telemetry writer"]
    Release --> Store
    Store --> History["Run history and dashboard"]
    History -->|"Read only"| Hub["Separate hub process for all factories"]
    Sessions["session record from a personal session"] -->|"Local session records"| Hub
    Human["Human or external merge process"] --> GH
    GH --> Actions["Target repository release workflow, if configured"]
```

The scheduler controls admission. Delivery controls PR publication, review and monitoring. The coder edits files in a worktree. The host verifies and commits them. The reviewer returns findings. The host checks and applies those results. See [package responsibilities](#package-structure--responsibilities).

## Execution Lifecycle

This diagram shows the usual issue path. See [review resume](#continuing-an-admitted-pr-through-ready) and [idle reconciliation](#idle-lifecycle-reconciliation) for other entry points.

```mermaid
sequenceDiagram
    participant S as Scheduler
    participant D as Delivery
    participant G as GitHub
    participant C as Coder
    participant R as Reviewer
    participant M as MCP child
    S->>G: Read open PR claims and eligible issues
    S->>S: Reserve the issue and slot
    S->>D: Dispatch the worker
    D->>D: Prepare an isolated worktree
    opt Setup commands declared
        D->>D: Verify the checkout, base and approval, then run setup once
    end
    alt Headless coder (default)
        D->>C: Run the issue workflow skill
        C-->>D: Return the assigned branch and edit list
    else Antigravity ACP coder
        D->>C: Verify edit settings and prompt in the issue worktree
        C->>M: Call submit_result for this attempt
        C-->>D: Report tool completion and end_turn
        D->>D: Revoke turn authority and validate submission
        Note over C: Idle while the independent reviewer runs
    end
    D->>D: Verify the checkout and commit the exact edits
    opt Checks declared
        D->>D: Run the checks on the commit, with up to two check repairs
    end
    D->>D: Pass the publication conflict gate
    D->>G: Push the gated head and create the PR
    D->>D: Reserve the new PR
    opt Reviewer configured
        loop Until Ready or a stop within the review budget
            D->>D: Check conflicts and verify the Draft head
            alt Headless review (default transport)
                D->>R: Review the verified Draft head
                R-->>D: Return verdict and findings
            else Antigravity ACP review adapter
                D->>R: Register attempt-scoped MCP server and send assignment over ACP
                R->>D: Request scoped reads and report completed inspection
                R->>M: Launch child and call submit_review over stdio
                M->>M: Atomically publish one private result
                M-->>R: Acknowledge submission
                R-->>D: Finish turn and shut down
                opt Clean turn and child shutdown
                    D->>D: Read and validate the bound result
                end
                D->>D: Clean up owned attempt state
                break Failed turn, invalid result, incomplete approval, revision drift or cleanup error
                    D->>D: Stop review before GitHub publication
                end
            end
            D->>G: Recheck the reviewed head
            D->>G: Post the review comment
            alt Changes requested and another round remains
                D->>D: Verify the head and review comment before an ACP fix
                D->>C: Run fix (verified ACP session gets a new attempt)
                D->>D: Run the declared checks on the fix commit
                D->>G: Push the verified fix commit
            else Changes requested at the round limit
                D->>G: Escalate if the Draft is eligible
            else Approved
                D->>D: Recheck conflicts against refreshed main
                alt Repair changed the head
                    Note over D,R: Review the new head in the same round
                else Conflict gate passes at the reviewed head
                    D->>G: Verify the approved Draft head again
                    D->>G: Attempt Ready once
                    opt Ready returns an error
                        D->>G: Read back Ready on the reviewed head
                        opt Ready remains unproven and the Draft is eligible
                            D->>G: Escalate the technical stop
                        end
                    end
                end
            end
        end
    end
    opt Review disabled or Ready accepted for the reviewed head
        D->>C: Close any retained ACP session
        alt Continuous mode with a positive PR limit and accepted Ready handoff
            D->>D: Clean up the worktree
            D-->>S: Transfer the monitor and release the slot
            S->>G: Observe the PR until terminal or repair
        else Inline monitoring
            D->>G: Monitor until merge or closure
        end
    end
    opt Worker retains the worktree
        D->>D: Release the worktree
        D-->>S: Return the worker outcome
    end
```

For the two MCP request sequences and the conditions for accepting a submission, see the [MCP review attempt lifecycle](operations.md#mcp-review-attempt-lifecycle).

By default the slot stays occupied through merge monitoring, also [after a restart](operations.md#ready-prs-and-slots). A positive `max_open_issue_prs` enables [bounded Ready handoff](#parallel-slots--claim-tracking) in continuous mode. A handoff or a failure can end the worker earlier. The root connects `SIGINT` and `SIGTERM` to one [shutdown controller](../internal/shutdown/shutdown.go) per factory or foreground resume. The first signal closes turn admission and cancels the scheduling context: discovery, Ready PR observation, the resume mailbox, merge and quota waits, retries, idle actions, outcome settlement and limit reads. Admitted turns keep the execution context, finish within their normal time limits and deliver their results, then the scheduler drains the mailbox and workers. The second signal cancels the execution context and ends the running agents. Agents and host commands such as Git and `gh` run in their own process group, or in a new console process group with a job object on Windows, so Ctrl+C in the terminal reaches only the factory. Cancellation or a timeout ends the whole group or job. A descendant that leaves its group on Linux or macOS is not stopped. The root then stops the live dashboard, drains telemetry, cleans up the runtime directory and releases repository ownership. If the telemetry writer did not drain in time, the root waits for it once more for a fixed time before exit. A second signal skips or ends this final wait. If the writer still runs after it, the log reports that telemetry was cut short. The root does not release the lock while the writer runs: the process exit ends the writer, and the operating system then frees the lock. See [shutdown tests](../shutdown_lock_test.go).

## Automated PR Review

The optional reviewer gates promotion from Draft to Ready. Review is off by default. A host-created issue PR starts Ready when review is disabled. See the [automated PR review spec](../openspec/specs/automated-pr-review/spec.md).

### Agent Configuration (`coder` / `reviewer`)

Configure both roles in the factory's `config.json`. Set `reviewer.provider` or `reviewer.binary` to enable review. The default review budget is three rounds. The two roles can use different providers and transports. See the [configuration reference](tool-setup.md#nested-coder-and-reviewer-configuration) and [config implementation](../internal/config/config.go).

The configuration maps to one worker binding per role. A binding joins the harness settings, a skill and a result contract. The host supplies the task context, the permissions and the contract independently of the skill. The startup log has one `worker binding` line per enabled role.

```mermaid
flowchart LR
    Coder["coder settings"] --> Implement["implement: implement-issue"]
    Coder --> Fix["fix: fix-review"]
    Coder --> Conflict["conflict: resolve-conflict"]
    Coder --> Archive["archive: archive-milestone"]
    Reviewer["reviewer settings, opt-in"] --> Review["review: review-pr, read-only"]
    Reviewer -.->|"enables"| Fix
    Labels["model: and effort: issue labels"] -->|"approved pair from coder_label_pairs"| Assignment["Coder settings of one assignment"]
    Assignment --> Implement
    Assignment --> Fix
    Assignment --> Conflict
    Implement --> CoderContract["coder result contract"]
    Fix --> CoderContract
    Conflict --> CoderContract
    Archive --> CoderContract
    Review --> ReviewContract["reviewer result contract"]
```

The archive worker starts only with `auto_archive_openspec` and `auto_close_milestone`, or with `dumb-factory archive`. The ACP reviewer uses review instructions compiled into the factory. Issue labels change the model and effort of one assignment only. The provider, binary, skills, reviewer, archive worker and other slots keep their settings. See [Coder settings per issue](tool-setup.md#coder-settings-per-issue).

Each worker resolves its skill from the main checkout before its harness starts:

```mermaid
flowchart TD
    Start["Resolve the skill of a role"] --> Explicit{"Configured path?"}
    Explicit -->|"Yes"| ReadExplicit["Read the configured file"]
    Explicit -->|"No"| Override{".dumb-factory/skills/name.md exists?"}
    Override -->|"Yes"| ReadOverride["Read the override"]
    Override -->|"No"| Legacy{".agents/skills/name/SKILL.md exists?"}
    Legacy -->|"Yes"| ReadLegacy["Read the legacy skill"]
    Legacy -->|"No"| Embedded["Use the built-in skill"]
    ReadExplicit --> Valid{"Inside the repository, readable and not empty?"}
    ReadOverride --> Valid
    ReadLegacy --> Valid
    Valid -->|"Yes"| Prompt["Start the prompt with the skill and log its source"]
    Valid -->|"No"| Stop["Stop the step before the harness starts"]
    Embedded --> Prompt
```

The factory writes no skill files. A disabled reviewer or archive resolves no skill. See [Skill resolution](tool-setup.md#skill-resolution) and the [resolver](../internal/skills/skills.go).

Omit `model` or `effort` to use the installed CLI's settings for that option. The factory forwards explicit values. Check that the selected CLI and account accept them in headless mode. T3 Code coder and reviewer selections apply to T3 sessions. Set the factory roles independently in `config.json`. See the [harness config spec](../openspec/specs/agent-harness-config/spec.md).

The coder settings also apply to review fixes, conflict repairs and archive runs. Check the effective settings in the startup log before dispatch. When you change settings, compare task duration, reported usage, review rounds and manual interventions. See [coder role support](../openspec/specs/multi-harness-coder/spec.md) and [reviewer role support](../openspec/specs/automated-pr-review/spec.md).

### Coder Harness Adapters

The coder works locally. It applies changes on the assigned branch, runs checks and reports every unstaged path. The host handles publication. The runner requires a valid `status`, an explicit `prUrl` that can be null, and a non-empty `summary`. See [coder adapter code](../internal/runner/coder.go) and [workflow skill setup](repo-setup.md#what-implement-issueskillmd-should-cover).

Every Claude coder, fix, conflict repair, archive and reviewer run denies `ScheduleWakeup` and `CronCreate` through `--disallowedTools`. A delayed wakeup would otherwise add a second result after the run ends. Edit-only runs also deny Git commands that stage, commit, push or switch branches. The Claude coder's allowed tools hold file tools, Git inspection and one `Bash(<program> *)` rule for the program of each [declared check](tool-setup.md#coder-permissions). These rules are not a sandbox.

### Host check step

The host runs the [declared checks](operations.md#host-check-step) before it publishes an issue PR and before each push of a review fix, a CI fix or a conflict repair to it. Archives run no checks.

```mermaid
flowchart TD
    Commit["Host commits the coder's edits"] --> Verify{"Checkout, head and approval confirmed?"}
    Verify -->|"No"| Withhold["Withhold the write and keep the commits on the local branch"]
    Verify -->|"Yes"| Run["Run every check in order on the commit"]
    Run -->|"All pass"| Recheck["Recheck the PR, head, mergeability and failed CI run"]
    Recheck --> Write["Publish or push exactly the checked SHA"]
    Run -->|"Unignored change, cancellation or shutdown"| Withhold
    Run -->|"A check fails or times out"| Budget{"Check repair left of two?"}
    Budget -->|"No"| Withhold
    Budget -->|"Yes"| Repair["Coder repairs the check and the host commits"]
    Repair --> Verify
```

A check repair after a conflict merge replaces the unpushed merge and keeps the conflict limits. Check repairs use neither the conflict repair budget nor another CI attempt. See [host check code](../internal/delivery/issue_checks.go) and the [command runner](../internal/repocmd/repocmd.go).

| Provider | Default binary | Write mode | Explicit model and effort |
|---|---|---|---|
| `claude` | `claude` | Print mode with `acceptEdits`, an allowed-tools list and denied scheduling tools | `--model`, `--effort` |
| Antigravity headless (default) | `agy` | `--mode accept-edits --sandbox` | `--model`, `--effort` |
| Antigravity ACP (opt-in) | `agy` | `acp --sandbox --include-default-customizations=false` with verified `accept-edits` | ACP session settings |
| `codex` | `codex` | `codex exec -s workspace-write --ephemeral` | `--model`, `-c model_reasoning_effort="<level>"` |

#### Antigravity prompt transport

In headless mode, both roles place optional `--model` and `--effort` before the final prompt flags. For small prompts, the runner appends `-p=<prompt>`. Local process inspection can show that argument. Above 120 KiB (12 KiB on Windows), the runner appends `--input-format stream-json -p=` and sends one stream-JSON user event on stdin. Both forms keep the same role mode, schema, model and effort settings. See [Antigravity prompt transport code](../internal/runner/agy_stream.go).

### PR & Commit Attribution

After creating a PR, delivery attaches `agent:<provider>` and any explicit `model:<name>` and `effort:<level>` forwarded to the coder. Before each label write, it checks that the PR still matches the published head and stage and has no hold. Label failures leave the PR in place. The code preserves existing label definitions. The host adds a provider-specific `Co-Authored-By` trailer. The round comment identifies the reviewer. See [label and trailer conventions](tool-setup.md#pr-labels-and-commit-attribution) and the [attribution spec](../openspec/specs/pr-attribution/spec.md).

### `Reviewer` Interface & Harness Adapters

`Reviewer.Review` returns `verdict`, `summary` and `comments`. The runner accepts `approve` or `request_changes`. Each finding has a file, line, severity and comment. A blocking finding invalidates approval. See [rejected reviewer answers](operations.md#rejected-reviewer-answers). Headless reviewers have a 15-minute timeout and headless coders have a 30-minute timeout by default, set by [`coder_timeout`](tool-setup.md#configuration-reference). Each headless invocation has a transcript. ACP bounds each handshake and turn to 30 minutes and records sanitized attempt data. See [reviewer adapter code](../internal/runner/reviewer.go).

| Provider | Read-only invocation without optional settings | Structured result |
|---|---|---|
| Claude | `claude -p --output-format stream-json --verbose --json-schema <schema> --allowedTools <inspection-tools> --disallowedTools ScheduleWakeup,CronCreate --max-turns 50 --settings <session-settings>` | Stream result envelope |
| Antigravity ACP (opt-in) | `agy acp --sandbox --include-default-customizations=false` with verified plan mode | Attempt-scoped MCP submission |
| Antigravity headless | `agy --output-format stream-json --json-schema <schema> --mode plan --sandbox -p=<prompt>` for inline input | Stream result envelope |
| Codex | `codex exec --json -s read-only --ephemeral --output-schema <schema-file> -o <result-file> -C <worktree> -` | Schema-checked output file |

Claude and Codex read the prompt on stdin. The Claude allowlist covers `Read`, `Glob`, `Grep`, and Git `diff`, `log`, `status` and `show`. Codex gets optional model and effort flags before the final `-`. Headless Antigravity gets them before its final prompt flags for either [prompt transport](#antigravity-prompt-transport).

For headless Claude and Codex, the host supplies the assigned head, the local `origin/main` commit, the unique merge base, the commit count, the clean checkout status and a bounded list of changed paths with statuses. If the list exceeds its limit, the prompt marks it incomplete and supplies a pinned command for the full listing. The supplied Git commands take precedence over moving refs in the review skill. The reviewer must read the full pinned diff and the requirements.

The host stops before starting the reviewer if the checkout is dirty, the branch or head differs from the assignment, the local base cannot be resolved, or there is no unique merge base. In the ordinary review loop, these failures escalate an eligible Draft PR. A resumed review stops at the failed check.

For headless Antigravity, delivery assembles the worktree status, commit history, tracked rules and referenced OpenSpec files with the full text diff. The prompt tells the reviewer to use that evidence without tools. Invalid or incomplete evidence stops the call. The complete review prompt has a 1 MiB host limit. See [Antigravity evidence assembly](../internal/delivery/agy_review.go).

For an initial review, a review after a fix, or an admitted resume that needs a fresh verdict, delivery selects ACP before collecting headless evidence. The host checks the PR and published head, verifies the clean checkout, branch and origin, and pins the base, merge base and head. One session receives the issue criteria, revisions, document references and changed paths in an assignment capped at 16 KiB. If the path list is too long, the assignment supplies a pinned Git command to list it. The patch stays in the checkout. [Assignment builder](../internal/delivery/acp_assignment.go)

The host accepts one validated `submit_review` after verified tool completion, `end_turn`, clean shutdown and a checkout and revision recheck. An approval also needs complete inspection evidence. The host checks the published revision again before posting the round comment. The usual fix, round-limit and Ready checks then apply. [Inspection and permission decisions](agent-runtime.md#verified-acp-inspection)

### Streaming progress and usage metrics

The runner sends sanitized activity and any reported turns, tokens and cost to delivery. Headless Claude and Antigravity read a terminal result from their stream. Codex reads progress and usage from stdout and takes the structured result from its output file. A Claude run can return several results when background work finishes after an answer. The last result decides if no result failed and no turn stayed unfinished. Results from outside the session, repeated results and gaps in their numbering fail the run. The runner bounds stdout records and validates the final result independently of progress. Raw output stays in the transcript. Unknown metrics stay unset. The limit windows in Claude's `rate_limit_event` records go to the telemetry writer for display only. See the [telemetry spec](../openspec/specs/run-telemetry-store/spec.md) and [transcript reference](tool-setup.md#per-run-transcript-logs).

### Draft PR Review/Fix Loop

1. Verify and record the Draft PR head before review.
2. Run the reviewer against that head.
3. Recheck the head before posting the round comment.
4. On `request_changes` with only suggestion comments, stop and hand the Draft to a person. Otherwise, with rounds left, run the coder on the same branch. Push the verified fix. Check the new head before the next round.
5. On `approve`, rerun the conflict gate. Review the new head in the same round if a repair changes it. Verify the approved Draft before marking it Ready.

After a fix or repair push, the host allows bounded [readback retries](operations.md#failed-github-actions-checks) while the PR snapshot or the listing of open PRs still shows the previous head. A different head stops pushes, reviews and the Ready transition without a retry. Only the handoff comment and label can follow. If the Ready call errors, one fresh read can confirm the expected head is Ready and still eligible. An equivalent transition by another actor in that window can look the same. If Ready remains unproven, the worker stops review and can escalate only on the eligible Draft.

At the round limit or on a technical stop, delivery can leave an escalation comment and add `automation-stopped` to the eligible Draft. Both writes use fresh PR checks. A technical stop after a repair returned a Ready PR to Draft is reported this way while the PR is eligible, also if the reads of its head disagree, a provider usage limit ends a `--once` run or a shutdown leaves no saved state for `resume`. The exception is a PR that cannot be read [after the host tried to post its approval](operations.md#failed-github-reads-after-a-review): it stays unchanged. A manual `needs-human-review` hold blocks automation. The open PR continues to claim its issue after the worker releases the slot. Otherwise shutdown cancels the loop without escalation. See [review loop code](../internal/delivery/review_loop.go).

#### Resuming review state

Ordinary issue review records checkpoints outside the worktree (see [review records](operations.md#review-records)). Resume uses them only with fresh GitHub evidence:

- A covered request for changes can start a fix when the exact unedited review comment is proven. The result is a preserved local commit.
- A stored verdict is posted only when the record proves its comment was never sent. The factory saves a pending intent first and settles it by an exact readback.
- After a technical stop, resume proves the hold from the recorded escalation, comment and label history. A changed head, human hold, incomplete history, corrupt or lapsed record, or exhausted budget stops it. The lower of the recorded and configured round budgets applies. See the [PR review resume spec](../openspec/specs/pr-review-resume/spec.md).
- An eligible handoff can end with a fresh approval after a confirmed preserved fix. The owner confirms the removal of the automatic hold before Ready, and the Ready transition on the same head before it retires the record. Human intervention or a missing event needs manual handling.
- A preserved fix is pushed only when the local branch and preservation ref name the recorded fix, it descends from the reviewed head and origin reports the expected old head. The host sends the pinned update at most once, and exact reads can confirm a pending push after a restart. See the [preserved push adapter](../internal/git/preserved_push.go).

#### Continuing an admitted PR through Ready

Run `dumb-factory resume --pr <number>` from the target clone. The command obtains the current full PR head SHA. When it takes the repository lock, it runs the recovery in the foreground with one slot and stops on quota exhaustion. When a continuous factory owns the lock, the command can submit the head to that owner's local mailbox. An admission reply confirms a reservation. The recovery outcome comes from the worker. See [resume procedure](operations.md#resume-an-interrupted-review) and [mailbox protocol](operations.md#resume-admission-mailbox).

The owner requires a configured reviewer and an exclusive claim on one open issue. New review or fix work requires an eligible Draft from the same repository targeting `main`. The admitted worker proves the current head, account and eligibility again at each step. An accepted fix push can advance the authorized head. Confirmed effects and exact record revisions determine what can continue after restart. Uncertain effects require positive readback.

The mailbox shares the scheduler's slot and issue registry and delivery's PR registry. On verified Ready the continuous worker monitors inline by default. In bounded mode it can transfer the claim to the background monitor after retiring the checkpoint and cleaning up. The foreground command reports success after verified Ready, record retirement and worktree cleanup. See [resume end-to-end test](../resume_e2e_test.go) and [scheduler admission tests](../internal/factory/resume_test.go).

### Conflict Recovery During Publication and Merge Waiting

The host refreshes `origin/main` and tests the pinned base and head with `git merge-tree --write-tree`. A confirmed conflict can start a coder repair. An inconclusive merge check gets bounded retries. A branch that is only behind main can pass the gate.

The host starts a non-committing merge of the pinned base SHA in the registered worktree. It records the index, including cleanly merged entries, and derives the conflict paths from unmerged entries. The coder resolves those files and runs repository checks. A clean automatic merge can still break the build or tests, for example when one side renames a function and the other adds a caller. The coder can therefore also edit the contents of existing regular files that differ between the previous head and the pinned base. The host refuses edits to any other file, and additions, deletions, mode changes and protected paths outside the conflict paths. It also refuses a cleanly merged file restored to its version at the previous head, the pinned base or a merge base, because that drops a whole side's change. Git metadata can remain read-only for the coder.

Before resuming after a quota pause and before staging, the host rechecks worktree registration, origin, branch, HEAD, MERGE_HEAD, index and edit scope. It stages only the conflict paths and the accepted edits to cleanly merged files, lists those files in the merge commit message and the log, and creates the merge commit with the configured provider's trailer. It verifies a clean checkout, the staged tree and exactly two parents in order (previous head, pinned base). It checks for conflict markers and preserved OpenSpec task completions. A non-force push sends the verified commit. Publication, review and monitoring share one budget of three logical repairs per PR per factory process. Quota waits preserve the interrupted repair's place in that budget.

While a PR is open, the monitor checks its identity, head, state, labels and mergeability. With review configured, a verified conflict on an eligible Ready issue PR returns the PR to Draft for repair and re-review. Eligible archive PRs use the same conflict gate and monitor. After a restart in continuous mode, the scheduler recovers monitors for the Ready PRs of the factory that claim an issue. Idle reconciliation can repair eligible Ready factory PRs that have no active owner, such as Milestone archive PRs.

If `main` requires up-to-date branches, the monitor and idle reconciliation also update a clean branch that is behind it. While claims keep idle work from running, the scheduler updates Milestone archive PRs in a separate pass every `poll_interval`. See [updating a branch behind main](#updating-a-branch-behind-main).

Escalations separate a changed PR or remote branch from a rejected coder edit, a local checkout that was not ready, a changed local merge state, a resolution that failed verification, an unsupported conflict and diverged local and PR branches. The host keeps the rejected work in its worktree or branch. These stops need a person:

- The conflict involves symlinks, submodules or protected paths, or more than 512 files.
- The fix needs a new file or a file neither side changed.
- The host rejects a coder edit. It keeps the work and does not use the remaining repairs.
- The correct fix restores a cleanly merged file to an earlier version, for example when both sides added the same helper.
- The three repairs are spent while main keeps moving.
- The factory stopped after returning the PR to Draft. Idle reconciliation reads only Ready PRs, and `resume` refuses a conflicting PR.
- Two PRs break each other without a textual conflict. The conflict gate reports a clean merge. If CI fails on the merge with main, CI recovery works on the PR branch without main and may not reproduce the failure.

Ambiguous ownership blocks writes. An external head change blocks repair and push. If GitHub confirms a conflict at the current head and the PR remains eligible, the monitor or idle reconciler can post an escalation comment and add `automation-stopped`. Each write requires fresh evidence for that head. Either hold label blocks repair. See [merge monitor](../internal/delivery/merge_monitor.go) and [idle conflict reconciliation](../internal/delivery/conflict_resume.go).

#### Updating a branch behind main

The merge monitor compares the PR head with `main` through the GitHub compare API. It does not rely on `mergeStateStatus`, which holds one state and can name another obstacle. It sends the update-branch request with the expected head SHA, so GitHub rejects it if the head changed. The request is asynchronous. A later PR read confirms the new head.

The same rules apply to a worker that waits for merge, a background monitor and idle reconciliation. For an issue PR that was continued with `resume`, has a background monitor or is tracked by idle reconciliation, the host verifies the exclusive issue claim again before the request. If it cannot, it sends nothing.

The host fetches the new head and accepts it as its own only under these conditions:

- It is a merge commit with exactly two parents in order: the previous factory head and a commit on `origin/main`.
- Its tree equals the result of `git merge-tree --write-tree` for these two commits.
- GitHub reports the `gh` account that sent the request as its author, and its commit date lies between the start of a request and one minute after its answer, with a tolerance of 5 seconds. A request that GitHub rejected, or that never reached GitHub, does not count.
- GitHub reports a valid signature made with its own key. A merge made locally does not have one, even if its author and date match.

Any other head is an external change. If a fetch or check fails, or GitHub cannot check the signature at the moment, the monitor reads the PR and tries again. The host reads the ID of the `gh` account right before each request and keeps it with the pending request. It sends no request from another account while that request can still land.

Pending requests are kept in memory. After a restart, a head that appears later than the first read has no known request, so it is an external change.

The update runs without a coder, a reviewer, a slot or a conflict repair. The host records the change size of the accepted head and does not count it as an external push. The local checkout moves to the accepted head by fast-forward before a CI or conflict repair. The fast-forward needs a clean checkout under the [policy for ignored files](operations.md#files-left-by-commands). Otherwise the checkout stays unchanged and no repair starts.

See [branch update](../internal/delivery/branch_update.go), [head verification](../internal/git/branch_update.go) and [operator behavior](operations.md#branches-behind-main).

#### Shared publication path

Issue and archive delivery share a publisher. It verifies the local checkout and any supplied PR. It reserves a supplied PR before the conflict gate. For a new PR it gates first, pushes the exact verified commit, creates the PR and then registers it for monitoring. Git checks the checkout and the origin fetch and push destinations. The push uses a non-force refspec pinned to the commit. A failed push can be confirmed by an exact remote branch read.

| | Issue PR | Archive PR |
|---|---|---|
| New PR | Uses `Closes #N` and the issue's Milestone if present | Uses `spec/archive-milestone-<M>` and attaches to that Milestone |
| Review | Starts in Draft when review is configured | Host-created PR starts Ready and goes to human review |
| End of delivery | Worker returns a result to the scheduler | Release reconciliation checks Milestone eligibility again |

On a create error or missing URL, the host reads once for a unique matching PR. The read checks repository, branch, head, stage, title, body, Milestone, author and creation window. A matching PR created by the same account in that window can look identical. Fresh eligibility checks still apply before attribution and later writes. See [publication tests](../internal/delivery/publication_matrix_test.go) and [create readback](../internal/github/pr_create_reconcile.go).

## Feature & Milestone Lifecycle Automation

The scheduler runs PR conflict reconciliation before optional Feature and Milestone work. It calls idle work after active workers, waiting PRs and queued repairs drain. Without `max_open_issue_prs`, PRs that wait for a person outside a slot do not delay it. Idle work excludes new slots and mailbox admissions, including while it waits for an archive PR.

### Configuration

`auto_close_features` enables Feature closure. `auto_close_milestone` enables release Milestone closure. With Milestone closure enabled, `auto_archive_openspec` adds the archive workflow. These flags default to false. See the [configuration reference](tool-setup.md#configuration-reference).

A completed Feature without a release Milestone has no automatic archive. Archive it with the foreground [`archive --feature` command](operations.md#archive-a-completed-feature).

### Idle Lifecycle Reconciliation

```mermaid
flowchart TD
    Idle["Enter idle pass"] --> Repair["Reconcile eligible Ready PR conflicts"]
    Repair --> Features["Check Feature children if enabled"]
    Features --> Milestone{"Milestone closure enabled and candidate found?"}
    Milestone -->|No| Done["Return to scheduler"]
    Milestone -->|Yes| Archive{"Archive required or already open?"}
    Archive -->|Yes| Wait["Reuse or publish archive PR and wait for merge"]
    Wait -->|Merged| Verify["Recheck closure and archive evidence"]
    Wait -->|Closed or failed| Open["Keep Milestone open"]
    Archive -->|No| Verify
    Verify -->|Eligible| Close["Close Milestone"]
    Verify -->|Ineligible or uncertain| Open
    Close --> Done
    Open --> Done
```

### Safety Guards

- Close a Feature only after discovery confirms at least one child and every child is closed. Child discovery uses checklist links, `Part of #F` references and native sub-issues. Native references preserve repository identity. See [Feature closure spec](../openspec/specs/feature-auto-close/spec.md).
- Close only an open `release/*` Milestone with at least one closed issue and zero open issues. The reconciler can reuse an existing archive PR when that PR accounts for the remaining open item. Recheck the Milestone and its issues before closure.
- Resolve referenced OpenSpec changes at a verified `origin/main` commit. Reuse an existing archive PR where eligible. After merge, check that the referenced changes are absent from refreshed main. A closed unmerged archive or failed archive keeps the Milestone open.
- Validate archive PR head and base repository names with the GitHub path rules before comparing them case-insensitively. A path component of `.` or `..` makes the lookup incomplete. A valid foreign head is ignored, while a deleted head or a different valid base for a matching head signals a conflict.
- If closing the Milestone returns an error, make one fresh read in the current pass. Accept only the same Milestone confirmed closed. See [Milestone release spec](../openspec/specs/milestone-auto-release/spec.md) and [Milestone reconciliation tests](../internal/release/milestone_reconcile_test.go).

The factory closes the Milestone. This repository's GitHub Actions workflow handles the release. A closed release Milestone or a pushed `release/*` tag can trigger that workflow. After verification it builds the binaries and publishes the GitHub Release. The Milestone path also creates the tag when needed. See [release workflow](../.github/workflows/release.yml) and [release tag token](../CONTRIBUTING.md#release-tag-token).

## Runtime Directory & Worktrees

The factory allocates a process runtime directory under `os.UserCacheDir()`, with a temporary-directory fallback. It creates `worktrees/issue-<N>` for issue work and named worktrees for archive, conflict and resume operations. These checkouts share Git metadata with the original clone. Factory work stays out of the primary working tree. See [runtime paths and cleanup](operations.md#runtime-directory-and-worktrees).

With [host-managed commits](tool-setup.md#host-managed-commits), delivery supplies a callback for Git operations. The runner validates the result before it invokes the callback. The manager checks the registered checkout, branch, pinned head and exact file set under its mutex. Dirty edit worktrees survive cleanup.

The worktree manager serializes host fetches with worktree and branch changes. A fetch that fails because another process changed or locked an `origin` tracking ref runs up to four times, 250 ms apart. The factory never removes Git lock files. Host fetches run with `LC_ALL=C`, so Git reports their errors in English. It verifies that the fetched main commit and `origin/main` agree. Conflict gates and archive tree reads use that exact commit after the mutex is released. Detached worktree preparation alone can fall back to local `HEAD` after a fetch failure when no usable `origin/main` exists. External Git processes and harness commands run outside the mutex.

For a [verified resume checkout](../internal/git/branch_worktree.go), the manager requires origin's PR branch at the expected SHA. It verifies the registered worktree and its private lock before a fast-forward, and refuses to reset divergent local work or take a reserved branch. When it releases a worktree, it checks registration ownership and can preserve unpublished commits under `refs/dumb-factory/preserved/`. Dirty or uncertain checkouts can survive shutdown, and an unproven registration needs manual investigation.

To remove a retained checkout with proven ownership, stop every writer in it, inspect its registration, save and verify its HEAD and any unreachable HEAD reflog commits under local refs, then run `git worktree unlock <path>` and `git worktree remove <path>`.

A hard kill can leave runtime files and Git registrations behind. Check that the factory stopped and inspect any retained checkout before deleting old runtime data. Startup pruning in continuous and `--once` modes removes stale Git metadata. Locked checkouts and runtime files can remain. See [runtime workspace spec](../openspec/specs/runtime-workspace/spec.md).

## Parallel Slots & Claim Tracking

`slots` defaults to one. Use `--slots <n>` to override it for one run. The scheduler reads open PR claims and then selects the lowest-numbered eligible issues up to the number of free slots. It skips active issues, cooldowns, parent Features and issues missing the configured readiness label. It checks native and textual blockers, then verifies each candidate's current state and reopen count. A merged issue needs a newer reopen event to run again in the same process. When remote reads finish, the scheduler rechecks live reservations before dispatch.

Open PRs can claim issues through closing references, closing keywords or an `issue-<N>` branch name. Discovery uses complete bounded listings. Incomplete claim data blocks dispatch for that pass. Incomplete blocker data defers the affected issue. Resume uses a stricter proof of one open local issue claimed by exactly one PR. See [issue claim spec](../openspec/specs/issue-claim-tracking/spec.md) and [selection tests](../internal/factory/selection_test.go).

At a continuous start the pool lists open PRs and recovers a monitor for each eligible Ready factory PR before the first dispatch. Without `max_open_issue_prs`, the claim of such a PR holds a slot, and the monitor repairs the PR in that slot. PRs beyond the slots stay in the background and precede new issues. See [Ready PRs and slots](operations.md#ready-prs-and-slots).

With a positive `max_open_issue_prs` in continuous mode, the pool reserves one place per new issue before dispatch. It counts the union of discovered and locally tracked issue PRs by repository and PR number, plus unpublished reservations. Manual, held and Draft PRs count. Reporting a verified publication replaces its reservation. At the limit the pool pauses fresh starts and keeps observing PRs. Eligible conflict and CI repairs take priority in the next available slot and reuse the PR's existing place. An issue remains claimed during handoff and repair, and its dependents still wait for closure.

For example, with `slots` set to two and `max_open_issue_prs` set to three, three Ready PRs can wait while both slots are free. To keep slots through merge again, stop the factory, remove the limit and restart. See [bounded Ready handoff operations](operations.md#bounded-ready-handoff).

`--once` ignores the PR limit and runs one batch of up to `slots` issues. It waits for the workers and runs one idle pass after successful discovery. It exits with code `1` for a discovery, worker or idle failure, or provider quota exhaustion. A technical escalation or closure without merge counts as failure. A normal handoff at the review round limit counts as success. A signal skips the idle pass. Discovery canceled by the signal is no failure, and work that the shutdown ended or left for resume counts as `stopped`. A drain exits with code `0` unless a failure happened, and a second signal that forces the batch to stop exits with code `1`. A second signal during the final telemetry wait [does not change the exit code](operations.md#stopping-and-resuming). The final batch line follows cleanup, also after a signal. See [exit codes](../README.md#exit-codes) and [worker pool spec](../openspec/specs/worker-pool/spec.md).

## Package Structure & Responsibilities

| Owner | Responsibility |
|---|---|
| [Root](../main.go) | Parse CLI flags, load config, acquire ownership, verify the clone, wire dependencies and map outcomes to exit codes. |
| [`internal/repoid`](../internal/repoid) | Split `owner/repo` without changing case. Share local naming rules across setup, storage and review markers. Git and GitHub use the more permissive repository path rules. |
| [`internal/config`](../internal/config) | Load and save factory settings. Resolve role providers, binaries, defaults, worker bindings, coder label pairs and repository commands. |
| [`internal/skills`](../internal/skills) | Embed the built-in skills and resolve the skill of each role read-only. |
| [`internal/repocmd`](../internal/repocmd) | Run one declared setup command or check with a time limit and bounded output, and report changes that Git does not ignore. |
| [`internal/factory`](../internal/factory/factory.go) | Discover candidates, manage slot and issue reservations, track cooldowns, schedule idle work and report batch results. |
| [`internal/scheduling`](../internal/scheduling/issues.go) | Rank candidates and decide eligibility from values supplied by the scheduler. |
| [`internal/delivery`](../internal/delivery) | Run issue, archive and resume workflows. Own PR reservations, publication, review, repair and monitoring. |
| [`internal/git`](../internal/git) and [`internal/github`](../internal/github) | Verify and execute Git and GitHub operations through host commands. |
| [`internal/runner`](../internal/runner) and [`internal/hostcmd`](../internal/hostcmd) | Adapt headless CLIs and Antigravity ACP sessions and manage subprocess deadlines, output and cancellation. Runner owns provider quota classification and pause coordination. |
| [`internal/launch`](../internal/launch/launch.go) | Start agent processes. Tell the scheduler whether a worker started one and why it failed before that. Let a caller refuse a start, for example after an [agent change](operations.md#change-the-agents). |
| [`internal/shutdown`](../internal/shutdown/shutdown.go) | Own the scheduling and execution contexts of one factory or foreground resume. Admit each agent turn before it starts and end scheduling waits on the first step. |
| [`internal/limits`](../internal/limits) | Read provider limit windows in the background. Own one adapter per provider, the read schedule and the backoff. |
| [`internal/release`](../internal/release) | Decide Feature and Milestone closure. Use delivery for archive PRs. |
| [`internal/store`](../internal/store) | Own local lock and state primitives, review records, mailbox, telemetry snapshots and session records. Read the usage in Claude Code and Codex session logs. |
| [`internal/dashboard`](../internal/dashboard) | Render offline and live views from store snapshots. |
| [`internal/panel`](../internal/panel) | Own what the dashboard and the hub share: Factory Panel styles, theme and time scripts, the provider limit reading, short amounts and the response headers with the Content Security Policy. |
| [`internal/fleet`](../internal/fleet) | Find repositories in the state directory and read overview and statistics snapshots and session records separately. Read only, without a repository lock. |
| [`internal/stats`](../internal/stats) | Calculate figures, coverage, comparisons and signals for the selected repositories and schedule. |
| [`internal/hub`](../internal/hub) | Serve the overview, statistics and their private JSON endpoints. Open each repository dashboard under `/r/<owner>/<repo>/`: the live one from its factory over HTTP, otherwise the saved report. |

### Dependency direction

The diagram shows selected package dependencies.

```mermaid
flowchart TD
    Main["Composition root"] --> Factory["Factory scheduler"]
    Main --> Delivery["Delivery"]
    Main --> Release["Release reconciler"]
    Main --> Dashboard["Dashboard"]
    Main --> Config["Config"]
    Main --> Hub["Hub"]
    Main --> Fleet["Fleet model"]
    Hub --> Fleet
    Hub --> Stats["Statistics"]
    Stats --> Fleet
    Stats --> Store
    Hub --> Panel["Shared page parts"]
    Hub --> Store["Store"]
    Fleet --> Store
    Dashboard --> Panel
    Panel --> Store
    Factory --> Scheduling["Selection rules"]
    Factory --> GitHub["GitHub"]
    Release --> Delivery
    Release --> Git["Git"]
    Delivery --> Git
    Delivery --> Runner["Runner"]
    Delivery --> ACP["ACP sessions"]
    ACP --> Runner
    ACP --> Git
    ACP --> Host
    ACP --> Store
    Delivery --> Host["Host commands"]
    Runner --> Host
    Dashboard --> Store
    Delivery --> Store
    Store --> Runner
    Store --> AtomicFile["Atomic file writes"]
    Config --> AtomicFile
```

The root injects worker callbacks, idle steps and quota policy into the scheduler. Delivery and release return their own outcomes. Root wiring maps them to scheduler results. Delivery receives a telemetry recorder and a review record handle from the owner. The root starts the writer and dashboard. For `dumb-factory hub`, the root starts [separate readers](../hub_cli.go) for the overview, statistics and session records. The [end-to-end test](../hub_e2e_test.go) covers two factories and one hub through a crash, a stop and a hub restart. See [delivery wiring](../delivery_wiring.go), [release wiring](../release_wiring.go) and [runner dependency tests](../internal/runner/boundary_test.go).

Boundary tests (`boundary_test.go` in the package directory) check direct production imports on all platforms. They allow transitive dependencies. They skip `_test.go` files, except that `release` checks all of them and `delivery` checks those in its own package.

Some packages may import only the listed internal packages. A new internal import fails the test.

| Package | Allowed internal imports |
|---|---|
| `store` | `atomicfile`, `folderpath`, `repoid`, `runner`. `os/exec` is forbidden. |
| `factory` | `config`, `github`, `launch`, `readypr`, `scheduling`, `shutdown`, `store` |
| `git` | `config`, `folderpath`, `hostcmd`, `repoid` |
| `github` | `git`, `hostcmd`, `repoid` |
| `runner/acp` | `git`, `hostcmd`, `jsonwire`, `launch`, `prompts`, `runner`, `shutdown`, `store` |

Other tests forbid listed imports. They keep `scheduling` and `shutdown` free of internal packages and I/O, `config`, `fleet`, `hub`, `panel` and `dashboard` free of orchestration, Git, GitHub and subprocess launches, and `limits` away from scheduling, delivery, Git, GitHub and the dashboard, so a reading cannot affect work. They also keep `stats` free of I/O, the hub, the dashboard and the runner, `runner` free of orchestration, Git and GitHub, `delivery` free of the factory and release, and `release` free of the factory.

## What `dumb-factory` Requires

### From the Local Environment

Install Git, authenticated `gh`, and the agent harnesses for the configured roles. Install the tools that the declared [repository commands](tool-setup.md#repository-commands) run. The factory needs no OpenSpec CLI. Run the factory from a clone whose `origin` identifies the configured repository. See [tool setup and token permissions](tool-setup.md#1-prerequisites).

### From GitHub & the Target Repository

Set up issue labels and dependency links. Skills are built in. Add a skill override only to change a procedure. Add OpenSpec references only if you enable archive automation. See [repository setup](repo-setup.md).

### Provider Quota Pause

Headless Claude, headless Antigravity and both Antigravity ACP roles recognize verified quota failures. Headless Codex uses ordinary harness error handling. Continuous mode shares the pause across slots and roles on that provider. The pause uses a reset time or bounded backoff. At expiry one caller probes recovery. A restart clears the pause. In `--once` the provider stays exhausted for the batch. See [quota detector](../internal/runner/quota.go) and [quota operations](tool-setup.md#provider-quota-pauses).

A waiting slot keeps its current work and review round. Active PR monitoring can continue. After a wait, issue and archive steps recheck eligibility. Review, fix and published conflict repair recheck the PR and expected head. Explicit resume rechecks its authorization and checkout before retrying the interrupted step. In continuous mode an [agent change](operations.md#change-the-agents) to another provider ends the wait of that role early, with the same checks. See [two-slot recovery tests](../internal/delivery/quota_recovery_test.go) and [resume step code](../internal/delivery/resume_step.go).

## Constraints & Current Limitations

- By default merge waits hold slots. With bounded Ready handoff, merge speed limits new starts once the PR limit is reached. Archive waits can also extend an idle pass. Use issue dependencies to sequence overlapping work.
- The factory needs headless CLIs that can run with the selected tools and permissions. Harness prompts and CLI modes set the role's working boundary. Follow the target repository's host setup for authentication and access.
- GitHub and Git reads can disagree after a write. Recovery requires the evidence described above. Resolve a refused or inconclusive operation manually when the evidence cannot be confirmed.

### Telemetry and restart

One writer per owned repository receives bounded updates from delivery and release. It writes versioned JSON summaries, JSONL events and the heartbeat outside worktrees. It produces the offline dashboard from snapshots. With `--ui` it supplies the same data to a live, read-only HTTP server. Heartbeats update the status file. Dashboard files update on recorded changes. Storage or dashboard failure can drop telemetry while work continues.

The factory writer saves [finished tasks](operations.md#task-records) in `tasks.json` and [daily usage and hourly slot time](operations.md#daily-records) in `daily.json`. The statistics reader in `internal/fleet` checks the pair against `state.json` and reads the latest limits. The hub passes the records to `internal/stats` and renders the result at [`/statistics`](statistics.md).

[`dumb-factory session record`](operations.md#record-a-session-outside-factories) reads the local logs of Claude Code or Codex and writes one record per root session to `.sessions` in the state directory. It makes no network or model call. The session reader in `internal/fleet` reads these records, and the hub shows them only on its local Statistics page as [Sessions outside factories](statistics.md#sessions-outside-factories). The hub writes nothing to `.sessions`, and its JSON endpoints leave the records out. The [end-to-end test](../session_hub_e2e_test.go) records an orchestrator of two pull requests and their authors and reviewers by folder with both harnesses, and reads the task totals from the page of a running hub.

The writer also keeps the last provider limit reading in `limits.json`. An older reading never replaces a newer one, unless the stored time is later than the current time because the clock was corrected. Readings wait outside the run update queue. The writer uses each accepted reading for [daily records](operations.md#daily-records) and writes the latest readings to `limits.json` once per batch. See [limit decoding](../internal/runner/limits.go) and [limit storage](../internal/store/limit_readings.go).

In continuous mode the root also starts the limit collector. One goroutine plans the reads and starts one goroutine per running read, so a slow provider delays neither another provider nor the scheduler. It skips a provider with a recent reading, stops a read after 30 seconds and doubles the interval of a failing provider up to two hours. An adapter gets a program and returns validated entries or a reason code, never provider text. `hostcmd.Converse` runs the program in its own process group (a job object on Windows) and stops all of it when the conversation ends. See [Provider limit reads](tool-setup.md#provider-limit-reads) and the [collector](../internal/limits/collector.go) and [adapter contract](../internal/limits/adapter.go).

On a restart, the store marks unfinished runs interrupted. Historical telemetry supplies status and metrics. Review continuations use their own durable records and require explicit admission. Use [run history and recovery](operations.md#run-history-and-recovery) for file locations and [dashboard operations](dashboard.md) for server settings.

## Planned Extension Points (v2)

See the [roadmap](roadmap.md#planned-release-order) and the [Open Factory Spec integration design](open-factory-spec.md). Main uses disposable worktrees, built-in delivery flows and the worker bindings above. Persistent slots, configurable blueprints and dashboard release notices with manual updates are tracked as separate changes.
