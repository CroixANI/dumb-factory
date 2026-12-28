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
    Config["Factory config and repository skills"] --> Root["CLI and repository owner"]
    Root --> Pool["Scheduler and slot registry"]
    Pool --> Delivery["Issue delivery and explicit resume"]
    Root -->|"Foreground resume under the lock"| Delivery
    Pool --> Release["Idle Feature and Milestone reconciliation"]
    Release --> Delivery
    Delivery --> Git["Git and disposable worktrees"]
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

By default the slot stays occupied through merge monitoring. A positive `max_open_issue_prs` enables [bounded Ready handoff](#parallel-slots--claim-tracking) in continuous mode. A handoff or a failure can end the worker earlier. The root connects `SIGINT` and `SIGTERM` to one [shutdown controller](../internal/shutdown/shutdown.go) per factory or foreground resume. The first signal closes turn admission and cancels the scheduling context: discovery, Ready PR observation, the resume mailbox, merge and quota waits, retries, idle actions, outcome settlement and limit reads. Admitted turns keep the execution context, finish within their normal time limits and deliver their results, then the scheduler drains the mailbox and workers. The second signal cancels the execution context and ends the running agents. Agents and host commands such as Git and `gh` run in their own process group, or in a new console process group with a job object on Windows, so Ctrl+C in the terminal reaches only the factory. Cancellation or a timeout ends the whole group or job. A descendant that leaves its group on Linux or macOS is not stopped. The root then stops the live dashboard, drains telemetry, cleans up the runtime directory and releases repository ownership. The lock stays held if the telemetry writer is still draining. See [shutdown tests](../shutdown_lock_test.go).

## Automated PR Review

The optional reviewer gates promotion from Draft to Ready. Review is off by default. A host-created issue PR starts Ready when review is disabled. See the [automated PR review spec](../openspec/specs/automated-pr-review/spec.md).

### Agent Configuration (`coder` / `reviewer`)

Configure both roles in the factory's `config.json`. Set `reviewer.provider` or `reviewer.binary` to enable review. The default review budget is three rounds. The coder uses `workflow_skill` for issue work and `archive_skill` for archive work. The headless reviewer uses `reviewer.skill`. The ACP reviewer uses review instructions compiled into the factory. The two roles can use different providers and transports. See the [configuration reference](tool-setup.md#nested-coder-and-reviewer-configuration) and [config implementation](../internal/config/config.go).

Omit `model` or `effort` to use the installed CLI's settings for that option. The factory forwards explicit values. Check that the selected CLI and account accept them in headless mode. T3 Code coder and reviewer selections apply to T3 sessions. Set the factory roles independently in `config.json`. See the [harness config spec](../openspec/specs/agent-harness-config/spec.md).

#### Model and effort selection

Use this guidance when you choose explicit settings. The entries are examples from the repository guides.

| Use | Factory role | Example `provider` / `model` / `effort` | Selection guidance |
|---|---|---|---|
| Routine issue work | `coder` | `codex` / `gpt-5.4` / `medium` | Start with a setting that passes the repository checks on a representative small issue. [Codex configuration example](tool-setup.md#nested-coder-and-reviewer-configuration) |
| Work across several components | `coder` | `claude` / `sonnet` / `high` | Try higher effort when the task needs more analysis. Check elapsed time and the resulting diff before using it for a full queue. [Claude configuration example](tool-setup.md#nested-coder-and-reviewer-configuration) |
| Independent PR review | `reviewer` | `claude` / `sonnet` / `medium` | Test the reviewer on a PR with a known defect. Use the role's own settings and round budget. [Mixed-role configuration example](tool-setup.md#example-antigravity-coder-with-claude-reviewer) |
| Antigravity in either role | `coder` or `reviewer` | `antigravity` / `gemini-4-neon` / `high` | Verify the role's headless result. For review, test with a representative diff and referenced specs. [Antigravity configuration examples](tool-setup.md#nested-coder-and-reviewer-configuration) |

The coder settings also apply to review fixes, conflict repairs and archive runs. Check the effective settings in the startup log before dispatch. Compare task duration, reported usage, review rounds and manual interventions when you change settings. See [coder role support](../openspec/specs/multi-harness-coder/spec.md) and [reviewer role support](../openspec/specs/automated-pr-review/spec.md).

### Coder Harness Adapters

The coder works locally. It applies changes on the assigned branch, runs checks and reports every unstaged path. The host handles publication. The runner requires a valid `status`, an explicit `prUrl` that can be null, and a non-empty `summary`. See [coder adapter code](../internal/runner/coder.go) and [workflow skill setup](repo-setup.md#what-implement-issueskillmd-should-cover).

Every Claude coder, fix, conflict repair, archive and reviewer run denies `ScheduleWakeup` and `CronCreate` through `--disallowedTools`. A delayed wakeup would otherwise add a second result after the run ends. Edit-only runs also deny Git commands that stage, commit, push or switch branches.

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

`Reviewer.Review` returns `verdict`, `summary` and `comments`. The runner accepts `approve` or `request_changes`. Each finding has a file, line, severity and comment. A blocking finding invalidates approval. Headless reviewers have a 15-minute timeout and headless coders have a 30-minute timeout by default, set by [`coder_timeout`](tool-setup.md#configuration-reference). Each headless invocation has a transcript. ACP bounds each handshake and turn to 30 minutes and records sanitized attempt data. See [reviewer adapter code](../internal/runner/reviewer.go).

| Provider | Read-only invocation without optional settings | Structured result |
|---|---|---|
| Claude | `claude -p --output-format stream-json --verbose --json-schema <schema> --allowedTools <inspection-tools> --disallowedTools ScheduleWakeup,CronCreate --max-turns 50 --settings <session-settings>` | Stream result envelope |
| Antigravity ACP (opt-in) | `agy acp --sandbox --include-default-customizations=false` with verified plan mode | Attempt-scoped MCP submission |
| Antigravity headless | `agy --output-format stream-json --json-schema <schema> --mode plan --sandbox -p=<prompt>` for inline input | Stream result envelope |
| Codex | `codex exec --json -s read-only --ephemeral --output-schema <schema-file> -o <result-file> -C <worktree> -` | Schema-checked output file |

Claude and Codex read the prompt on stdin. The Claude allowlist covers `Read`, `Glob`, `Grep`, and Git `diff`, `log`, `status` and `show`. Codex gets optional model and effort flags before the final `-`. Headless Antigravity gets them before its final prompt flags for either [prompt transport](#antigravity-prompt-transport).

For headless Antigravity, delivery assembles the worktree status, commit history, tracked rules and referenced OpenSpec files with the full text diff. The prompt tells the reviewer to use that evidence without tools. Invalid or incomplete evidence stops the call. The complete review prompt has a 1 MiB host limit. See [Antigravity evidence assembly](../internal/delivery/agy_review.go).

For an initial review, a review after a fix, or an admitted resume that needs a fresh verdict, delivery selects ACP before collecting headless evidence. The host checks the PR and published head, verifies the clean checkout, branch and origin, and pins the base, merge base and head. One session receives the issue criteria, revisions, document references and changed paths in an assignment capped at 16 KiB. If the path list is too long, the assignment supplies a pinned Git command to list it. The patch stays in the checkout. [Assignment builder](../internal/delivery/acp_assignment.go)

The host accepts one validated `submit_review` after verified tool completion, `end_turn`, clean shutdown and a checkout and revision recheck. An approval also needs complete inspection evidence. The host checks the published revision again before posting the round comment. The usual fix, round-limit and Ready checks then apply. [Inspection and permission decisions](agent-runtime.md#verified-acp-inspection)

### Streaming progress and usage metrics

The runner sends sanitized activity and any reported turns, tokens and cost to delivery. Headless Claude and Antigravity read a terminal result from their stream and can parse supported legacy JSON on non-stream runs. A Claude run can return several results when background work finishes after an answer and starts another turn. The last result decides if no result failed and no turn stayed unfinished. Token and turn counts are summed, while cost is already a running total. Results from outside the session, repeated results and gaps in their numbering fail the run. Claude also starts with messages from other sessions refused. Codex reads progress and usage from stdout and takes the structured result from its output file. The runner bounds stdout records and validates the final result independently of progress. Raw output stays in the transcript. Unknown metrics stay unset. The limit windows in Claude's `rate_limit_event` records go to the telemetry writer during the run. They are display only; quota detection reads the rejection in the same record separately. See the [telemetry spec](../openspec/specs/run-telemetry-store/spec.md) and [transcript reference](tool-setup.md#per-run-transcript-logs).

### Draft PR Review/Fix Loop

1. Verify and record the Draft PR head before review.
2. Run the reviewer against that head.
3. Recheck the head before posting the round comment.
4. On `request_changes` with rounds left, run the coder on the same branch. Push the verified fix. Check the new head before the next round.
5. On `approve`, rerun the conflict gate. Review the new head in the same round if a repair changes it. Verify the approved Draft before marking it Ready.

After a fix or repair push, the host allows bounded readback retries for a stale snapshot of the previous head. A different head stops that path. If the Ready call errors, one fresh read can confirm the expected head is Ready and still eligible. An equivalent transition by another actor in that window can look the same. If Ready remains unproven, the worker stops review and can escalate only on the eligible Draft.

At the round limit or on a technical stop, delivery can leave an escalation comment and add `automation-stopped` to the eligible Draft. Both writes use fresh PR checks. A manual `needs-human-review` hold blocks automation. The open PR continues to claim its issue after the worker releases the slot. Shutdown cancels the loop without escalation. See [review loop code](../internal/delivery/review_loop.go).

#### Resuming a fix after review comment readback

Ordinary issue review records checkpoints outside the worktree. A covered request for changes can authorize a fix when fresh GitHub history proves the exact unedited review comment. The checkpoint saves the confirmed comment ID and starts the fix under a revision check. The result is a preserved local commit. See [review records](operations.md#review-records).

#### Publishing a stored review comment

Resume can post an eligible stored verdict when the record proves its comment was never sent. It saves a pending intent before dispatch and requires an exact match on readback. A pending intent can be confirmed after restart with that evidence. An absent marker alone gives no authority to post. See [resume decision policy](../internal/delivery/resume_decision.go).

#### Resuming review after a technical stop

Resume proves the technical hold from the recorded escalation, comment and label history. When the record is missing, a supported legacy fix failure can use the exact legacy comments and label history. A corrupt or lapsed record stops that path. A changed head, human hold, incomplete history or exhausted budget also stops continuation. The decision uses the lower of the recorded and configured round budgets. See [handoff proof](../internal/delivery/handoff_proof.go) and the [PR review resume spec](../openspec/specs/pr-review-resume/spec.md).

#### Completing a record-backed technical handoff

For an eligible handoff, the owner can publish a fresh approval after a confirmed preserved fix. The owner proves which automatic hold it can remove. It confirms the removal event before the Ready call and confirms the Ready transition on the same head before retiring the record. A supported unheld promotion follows its own provenance check and Ready journal. Human intervention or a missing event requires manual handling. GitHub reads and writes are separate calls. See [review record timing and promotion rules](operations.md#review-records).

#### Publishing a preserved fix

The host verifies that the local branch and preservation ref name the recorded fix, that the fix descends from the reviewed head, and that origin still reports the expected old head. It rechecks admission and saves the pending push intent before sending the pinned update. The Git adapter guards the old and new object IDs. Exact reads from origin and GitHub can confirm a pending push after restart. The host sends a pending push at most once. See [preserved push adapter](../internal/git/preserved_push.go).

#### Continuing an admitted PR through Ready

Run `dumb-factory resume --pr <number>` from the target clone. The command obtains the current full PR head SHA. When it takes the repository lock, it runs the recovery in the foreground with one slot and stops on quota exhaustion. When a continuous factory owns the lock, the command can submit the head to that owner's local mailbox. An admission reply confirms a reservation. The recovery outcome comes from the worker. See [resume procedure](operations.md#resume-an-interrupted-review) and [mailbox protocol](operations.md#resume-admission-mailbox).

The owner requires a configured reviewer and an exclusive claim on one open issue. New review or fix work requires an eligible Draft from the same repository targeting `main`. The admitted worker proves the current head, account and eligibility again at each step. An accepted fix push can advance the authorized head. Confirmed effects and exact record revisions determine what can continue after restart. Uncertain effects require positive readback.

The mailbox shares the scheduler's slot and issue registry and delivery's PR registry. On verified Ready the continuous worker monitors inline by default. In bounded mode it can transfer the claim to the background monitor after retiring the checkpoint and cleaning up. The foreground command reports success after verified Ready, record retirement and worktree cleanup. See [resume end-to-end test](../resume_e2e_test.go) and [scheduler admission tests](../internal/factory/resume_test.go).

### Conflict Recovery During Publication and Merge Waiting

The host refreshes `origin/main` and tests the pinned base and head with `git merge-tree --write-tree`. A confirmed conflict can start a coder repair. An inconclusive merge check gets bounded retries. A branch that is only behind main can pass the gate.

The host starts a non-committing merge of the pinned base SHA in the registered worktree. It records the index, including cleanly merged entries, and derives the conflict paths from unmerged entries. The coder resolves those files and runs repository checks. A clean automatic merge can still break the build or tests, for example when one side renames a function and the other adds a caller. The coder can therefore also edit the contents of existing regular files that differ between the previous head and the pinned base. The host refuses edits to any other file, and additions, deletions, mode changes and protected paths outside the conflict paths. It also refuses a cleanly merged file restored to its version at the previous head, the pinned base or a merge base, because that drops a whole side's change. Git metadata can remain read-only for the coder.

Before resuming after a quota pause and before staging, the host rechecks worktree registration, origin, branch, HEAD, MERGE_HEAD, index and edit scope. It stages only the conflict paths and the accepted edits to cleanly merged files, lists those files in the merge commit message and the log, and creates the merge commit with the configured provider's trailer. It verifies a clean checkout, the staged tree and exactly two parents in order (previous head, pinned base). It checks for conflict markers and preserved OpenSpec task completions. A non-force push sends the verified commit. Publication, review and monitoring share one budget of three logical repairs per PR per factory process. Quota waits preserve the interrupted repair's place in that budget.

While a PR is open, the monitor checks its identity, head, state, labels and mergeability. With review configured, a verified conflict on an eligible Ready issue PR returns the PR to Draft for repair and re-review. Eligible archive PRs use the same conflict gate and monitor. Idle reconciliation can repair eligible Ready factory PRs that have no active owner.

Escalations separate a changed PR or remote branch from a rejected coder edit, a local checkout that was not ready, a changed local merge state, a resolution that failed verification, an unsupported conflict and diverged local and PR branches. The host keeps the rejected work in its worktree or branch. These stops need a person:

- The conflict involves symlinks, submodules or protected paths, or more than 512 files.
- The fix needs a new file or a file neither side changed.
- The host rejects a coder edit. It keeps the work and does not use the remaining repairs.
- The correct fix restores a cleanly merged file to an earlier version, for example when both sides added the same helper.
- The three repairs are spent while main keeps moving.
- The factory stopped after returning the PR to Draft. Idle reconciliation reads only Ready PRs, and `resume` refuses a conflicting PR.
- Two PRs break each other without a textual conflict. The conflict gate reports a clean merge. If CI fails on the merge with main, CI recovery works on the PR branch without main and may not reproduce the failure.

Ambiguous ownership blocks writes. An external head change blocks repair and push. If GitHub confirms a conflict at the current head and the PR remains eligible, the monitor or idle reconciler can post an escalation comment and add `automation-stopped`. Each write requires fresh evidence for that head. Either hold label blocks repair. See [merge monitor](../internal/delivery/merge_monitor.go) and [idle conflict reconciliation](../internal/delivery/conflict_resume.go).

#### Shared publication path

Issue and archive delivery share a publisher. It verifies the local checkout and any supplied PR. It reserves a supplied PR before the conflict gate. For a new PR it gates first, pushes the exact verified commit, creates the PR and then registers it for monitoring. Git checks the checkout and the origin fetch and push destinations. The push uses a non-force refspec pinned to the commit. A failed push can be confirmed by an exact remote branch read.

| | Issue PR | Archive PR |
|---|---|---|
| New PR | Uses `Closes #N` and the issue's Milestone if present | Uses `spec/archive-milestone-<M>` and attaches to that Milestone |
| Review | Starts in Draft when review is configured | Host-created PR starts Ready and goes to human review |
| End of delivery | Worker returns a result to the scheduler | Release reconciliation checks Milestone eligibility again |

On a create error or missing URL, the host reads once for a unique matching PR. The read checks repository, branch, head, stage, title, body, Milestone, author and creation window. A matching PR created by the same account in that window can look identical. Fresh eligibility checks still apply before attribution and later writes. See [publication tests](../internal/delivery/publication_matrix_test.go) and [create readback](../internal/github/pr_create_reconcile.go).

## Feature & Milestone Lifecycle Automation

The scheduler runs PR conflict reconciliation before optional Feature and Milestone work. It calls idle work after active workers, waiting PRs and queued repairs drain. Idle work excludes new slots and mailbox admissions, including while it waits for an archive PR.

### Configuration

`auto_close_features` enables Feature closure. `auto_close_milestone` enables release Milestone closure. With Milestone closure enabled, `auto_archive_openspec` adds the archive workflow. These flags default to false. See the [configuration reference](tool-setup.md#configuration-reference).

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

The factory closes the Milestone. This repository's GitHub Actions workflow handles the release. A closed release Milestone or a pushed `release/*` tag can trigger that workflow. After verification it builds the binaries and publishes the GitHub Release. The Milestone path also creates the tag when needed. See [release workflow](../.github/workflows/release.yml).

## Runtime Directory & Worktrees

The factory allocates a process runtime directory under `os.UserCacheDir()`, with a temporary-directory fallback. It creates `worktrees/issue-<N>` for issue work and named worktrees for archive, conflict and resume operations. These checkouts share Git metadata with the original clone. Factory work stays out of the primary working tree. See [runtime paths and cleanup](operations.md#runtime-directory-and-worktrees).

With [host-managed commits](tool-setup.md#host-managed-commits), delivery supplies a callback for Git operations. The runner validates the result before invoking the callback. The manager checks the registered checkout, branch, pinned head and exact file set under its mutex. Dirty edit worktrees survive cleanup.

The worktree manager serializes host fetches with worktree and branch changes. It verifies that the fetched main commit and `origin/main` agree. Conflict gates and archive tree reads use that exact commit after the mutex is released. These checks require a successful refresh. Detached worktree preparation alone can fall back to local `HEAD` after a fetch failure when no usable `origin/main` exists. External Git processes and harness commands run outside the manager mutex. See [refresh tests](../internal/git/refresh_test.go).

For a [verified resume checkout](../internal/git/branch_worktree.go), the manager requires origin's PR branch at the expected SHA. It verifies the registered worktree and its private lock before a fast-forward. It refuses to reset divergent local work or take an already reserved branch. During [worktree release](../internal/git/branch_worktree_release.go), the manager checks [registration ownership](../internal/git/branch_worktree_ownership.go) before removal and can [preserve unpublished commits](../internal/git/branch_worktree_preserve.go) under `refs/dumb-factory/preserved/`. Dirty or uncertain checkouts can survive shutdown. An unproven registration requires manual investigation. See [branch worktree tests](../internal/git/branch_worktree_test.go).

Before removing a retained checkout with proven ownership, stop every writer in it. Inspect the worktree registration and its private Git directory. Save and verify its HEAD and every otherwise unreachable worktree HEAD reflog commit under local refs. Use both object IDs in each `logs/HEAD` entry. If the checkout directory is missing, also read the registered HEAD with `git worktree list --porcelain`. After you verify the saved work and the registration, use `git worktree unlock <path>` and then `git worktree remove <path>`. See [verified worktree recovery design](../openspec/changes/archive/2026-12-21-resume-pr-review/tasks.md#2-targeted-continuation).

A hard kill can leave runtime files and Git registrations behind. Check that the factory stopped and inspect any retained checkout before deleting old runtime data. Startup pruning in continuous and `--once` modes removes stale Git metadata. Locked checkouts and runtime files can remain. See [runtime workspace spec](../openspec/specs/runtime-workspace/spec.md).

## Parallel Slots & Claim Tracking

`slots` defaults to one. Use `--slots <n>` to override it for one run. The scheduler reads open PR claims and then selects the lowest-numbered eligible issues up to the number of free slots. It skips active issues, cooldowns, parent Features and issues missing the configured readiness label. It checks native and textual blockers, then verifies each candidate's current state and reopen count. A merged issue needs a newer reopen event to run again in the same process. When remote reads finish, the scheduler rechecks live reservations before dispatch.

Open PRs can claim issues through closing references, closing keywords or an `issue-<N>` branch name. Discovery uses complete bounded listings. Incomplete claim data blocks dispatch for that pass. Incomplete blocker data defers the affected issue. Resume uses a stricter proof of one open local issue claimed by exactly one PR. See [issue claim spec](../openspec/specs/issue-claim-tracking/spec.md) and [selection tests](../internal/factory/selection_test.go).

With a positive `max_open_issue_prs` in continuous mode, the pool reserves one place per new issue before dispatch. It counts the union of discovered and locally tracked issue PRs by repository and PR number, plus unpublished reservations. Manual, held and Draft PRs count. Reporting a verified publication replaces its reservation. At the limit the pool pauses fresh starts and keeps observing PRs. Eligible conflict and CI repairs take priority in the next available slot and reuse the PR's existing place. An issue remains claimed during handoff and repair, and its dependents still wait for closure.

For example, with `slots` set to two and `max_open_issue_prs` set to three, three Ready PRs can wait while both slots are free. To restore inline merge waiting, stop the factory, remove the limit and restart. See [bounded Ready handoff operations](operations.md#bounded-ready-handoff).

`--once` ignores the PR limit and runs one batch of up to `slots` issues. It waits for the workers and runs one idle pass after successful discovery. It exits with code `1` for a discovery, worker or idle failure, or provider quota exhaustion. A technical escalation or closure without merge counts as failure. A normal handoff at the review round limit counts as success. A signal skips the idle pass. Discovery canceled by the signal is no failure, and work that the shutdown ended or left for resume counts as `stopped`. A drain exits with code `0` unless a failure happened, and a second signal exits with code `1`. The final batch line follows cleanup, also after a signal. See [exit codes](../README.md#exit-codes) and [worker pool spec](../openspec/specs/worker-pool/spec.md).

## Package Structure & Responsibilities

| Owner | Responsibility |
|---|---|
| [Root](../main.go) | Parse CLI flags, load config, acquire ownership, verify the clone, wire dependencies and map outcomes to exit codes. |
| [`internal/repoid`](../internal/repoid) | Split `owner/repo` without changing case. Share local naming rules across setup, storage and review markers. Git and GitHub use the more permissive repository path rules. |
| [`internal/config`](../internal/config) | Load and save factory settings. Resolve role providers, binaries and defaults. |
| [`internal/factory`](../internal/factory/factory.go) | Discover candidates, manage slot and issue reservations, track cooldowns, schedule idle work and report batch results. |
| [`internal/scheduling`](../internal/scheduling/issues.go) | Rank candidates and decide eligibility from values supplied by the scheduler. |
| [`internal/delivery`](../internal/delivery) | Run issue, archive and resume workflows. Own PR reservations, publication, review, repair and monitoring. |
| [`internal/git`](../internal/git) and [`internal/github`](../internal/github) | Verify and execute Git and GitHub operations through host commands. |
| [`internal/runner`](../internal/runner) and [`internal/hostcmd`](../internal/hostcmd) | Adapt headless CLIs and Antigravity ACP sessions and manage subprocess deadlines, output and cancellation. Runner owns provider quota classification and pause coordination. |
| [`internal/shutdown`](../internal/shutdown/shutdown.go) | Own the scheduling and execution contexts of one factory or foreground resume. Admit each agent turn before it starts and end scheduling waits on the first step. |
| [`internal/limits`](../internal/limits) | Read provider limit windows in the background. Own one adapter per provider, the read schedule and the backoff. |
| [`internal/release`](../internal/release) | Decide Feature and Milestone closure. Use delivery for archive PRs. |
| [`internal/store`](../internal/store) | Own local lock and state primitives, review records, mailbox and telemetry snapshots. |
| [`internal/dashboard`](../internal/dashboard) | Render offline and live views from store snapshots. |
| [`internal/panel`](../internal/panel) | Own what the dashboard and the hub share: Factory Panel styles, theme and time scripts, the provider limit reading, short amounts and the response headers with the Content Security Policy. |
| [`internal/fleet`](../internal/fleet) | Find every repository in the state directory and build one immutable snapshot of all factories. Read only, without a repository lock. |
| [`internal/hub`](../internal/hub) | Serve the overview of all factories and its private JSON from fleet snapshots. Open each repository dashboard under `/r/<owner>/<repo>/`: the live one from its factory over HTTP, otherwise the saved report. |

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
    Delivery --> Host["Host commands"]
    Runner --> Host
    Dashboard --> Store
    Delivery --> Store
    Store --> Runner
    Store --> AtomicFile["Atomic file writes"]
    Config --> AtomicFile
```

The root injects worker callbacks, idle steps and quota policy into the scheduler. Delivery and release return their own outcomes. Root wiring maps them to scheduler results. Delivery receives a telemetry recorder and a review record handle from the owner. The root starts the writer and dashboard. For `dumb-factory hub`, the root starts the fleet reader instead and passes each snapshot to every configured output through one [small interface](../hub_cli.go). The [end-to-end test](../hub_e2e_test.go) covers two factories and one hub through a crash, a stop and a hub restart. See [delivery wiring](../delivery_wiring.go), [release wiring](../release_wiring.go) and [runner dependency tests](../internal/runner/boundary_test.go).

The following tests check direct production imports across all platforms. They skip `_test.go` files and allow transitive dependencies. For example, the dashboard can read store snapshots even though store uses runner types.

| Package and test | Boundary |
|---|---|
| [`scheduling`](../internal/scheduling/boundary_test.go) | Keep selection pure. The test rejects all internal packages, `log` and its subpackages (including `log/slog` and `log/syslog`), and common I/O entry points for files, processes, networking and system calls. |
| [`store`](../internal/store/boundary_test.go) | Persist state independently of factory, delivery, release and dashboard. Use runner for submission types and atomicfile for durable writes. |
| [`dashboard`](../internal/dashboard/boundary_test.go) | Render store snapshots and serve HTTP locally. Keep task orchestration, agent execution, MCP result handling, subprocess launches and GitHub access outside the dashboard. The rule also excludes `internal/git` and all its subpackages because they can launch Git commands. |
| [`fleet`](../internal/fleet/boundary_test.go) | Read stored state into a model that is independent of any output. Keep HTTP, HTML, the dashboard, orchestration, Git, GitHub and subprocess launches out. |
| [`hub`](../internal/hub/boundary_test.go) | Render fleet snapshots and pass on finished dashboards. Keep the dashboard package, orchestration, Git, GitHub and subprocess launches out. |
| [`panel`](../internal/panel/boundary_test.go) | Hold shared page parts without knowing the pages that use them. |
| [`factory`](../internal/factory/boundary_test.go) | Use GitHub for discovery and scheduling for selection. Invoke delivery and release through callbacks. |
| [`limits`](../internal/limits/boundary_test.go) | Read limits through provider programs started by hostcmd and pass them to the store. Keep scheduling, delivery, Git, GitHub and the dashboard out, so a reading cannot affect work. |
| [`config`](../internal/config/boundary_test.go) | Read settings and publish them through atomicfile. Leave orchestration, Git, GitHub, agent protocols and subprocess launches to callers. |
| [`shutdown`](../internal/shutdown/boundary_test.go) | Keep the controller free of internal packages, logging and I/O, so every layer can ask it for admission. |

## What `dumb-factory` Requires

### From the Local Environment

Install Git, authenticated `gh`, and the agent harnesses for the configured roles. Install the verification tools required by the target repository. Run the factory from a clone whose `origin` identifies the configured repository. See [tool setup and token permissions](tool-setup.md#1-prerequisites).

### From GitHub & the Target Repository

Set up the workflow skill, issue labels and dependency links. Add the reviewer skill if you enable headless review. Add the archive skill and OpenSpec references if you enable archive automation. See [repository setup](repo-setup.md).

### Provider Quota Pause

Headless Claude and both Antigravity ACP roles recognize verified quota failures. Headless Antigravity and Codex use ordinary harness error handling. Continuous mode shares the pause across slots and roles on that provider. The pause uses a reset time or bounded backoff. At expiry one caller probes recovery. A restart clears the pause. In `--once` the provider stays exhausted for the batch. See [quota detector](../internal/runner/quota.go) and [quota operations](tool-setup.md#provider-quota-pauses).

A waiting slot keeps its current work and review round. Active PR monitoring can continue. After a wait, issue and archive steps recheck eligibility. Review, fix and published conflict repair recheck the PR and expected head. Explicit resume rechecks its authorization and checkout before retrying the interrupted step. See [two-slot recovery tests](../internal/delivery/quota_recovery_test.go) and [resume step code](../internal/delivery/resume_step.go).

## Constraints & Current Limitations

- By default merge waits hold slots. With bounded Ready handoff, merge speed limits new starts once the PR limit is reached. Archive waits can also extend an idle pass. Use issue dependencies to sequence overlapping work.
- The factory needs headless CLIs that can run with the selected tools and permissions. Harness prompts and CLI modes set the role's working boundary. Follow the target repository's host setup for authentication and access.
- GitHub and Git reads can disagree after a write. Recovery requires the evidence described above. Resolve a refused or inconclusive operation manually when the evidence cannot be confirmed.

### Telemetry and restart

One writer per owned repository receives bounded updates from delivery and release. It writes versioned JSON summaries, JSONL events and the heartbeat outside worktrees. It produces the offline dashboard from snapshots. With `--ui` it supplies the same data to a live, read-only HTTP server. Heartbeats update the status file. Dashboard files update on recorded changes. Storage or dashboard failure can drop telemetry while work continues.

The writer also keeps the last provider limit reading in `limits.json`. An older reading never replaces a newer one, unless the stored time is later than the current time because the clock was corrected. New readings wait outside the update queue, one per provider, so a burst cannot displace run updates and causes one write. See [limit decoding](../internal/runner/limits.go) and [limit storage](../internal/store/limit_readings.go).

In continuous mode the root also starts the limit collector. One goroutine plans the reads and starts one goroutine per running read, so a slow provider delays neither another provider nor the scheduler. It skips a provider with a recent reading, stops a read after 30 seconds and doubles the interval of a failing provider up to two hours. A read that used the model stops the reads of that provider until a restart. After every pass the writer publishes a new snapshot, which ages old readings on an idle page. An adapter gets a program and returns validated entries or a reason code, never provider text. The Claude adapter runs `/usage` in headless mode with its input closed and accepts the report only after a successful result with zero turns and zero cost. The Codex adapter asks `codex app-server` for the rate limits without a thread or turn. The Antigravity adapter runs `agy usage --json` without a session, only when the operator lists it, and reads standard error only to recognize a signed-out run. A new provider needs one file with its adapter and one line in the `adapters` map. `hostcmd.Converse` runs the program in its own process group, or a job object on Windows, and stops all of it when the conversation ends. A descendant that leaves the process group on Linux or macOS is not stopped, but the conversation waits for its standard error no longer than a short grace period. See [collector](../internal/limits/collector.go), [adapter contract](../internal/limits/adapter.go), [Claude adapter](../internal/limits/claude.go), [Codex adapter](../internal/limits/codex.go) and [Antigravity adapter](../internal/limits/antigravity.go).

On a restart, the store marks unfinished runs interrupted. Historical telemetry supplies status and metrics. Review continuations use their own durable records and require explicit admission. Use [run history and recovery](operations.md#run-history-and-recovery) for file locations and [dashboard operations](operations.md#dashboard) for server settings.

## Planned Extension Points (v2)

See the [roadmap](roadmap.md#planned-release-order) and the [Open Factory Spec integration design](open-factory-spec.md). Main uses disposable worktrees and built-in delivery flows. Persistent slots, embedded skills, configurable blueprints and dashboard release notices with manual updates are tracked as separate changes.
