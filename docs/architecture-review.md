# Architecture review of dumb-factory

**December 18, 2026 · Discussion draft**

This document records a design review and a proposed refactoring plan. No implementation is included. It describes the reviewed snapshots, not the current release.

**Post-0.0.6 handoff:** Release `0.0.6` shipped at `14b8043`. R07’s final single-batch report is implemented in CLI shutdown; R20’s quota continuation and R21’s telemetry and dashboard wiring are also integrated. These shipped capabilities do not by themselves establish that every broader refactoring acceptance criterion or follow-up risk in those proposals is resolved. Recheck current code and specifications before planning further work.

## Scope and method

| Snapshot at the time of review | Commit | Coverage |
|---|---|---|
| Local main | `94f6b30` | Release 0.0.5 |
| Local origin/main | `d01b897` | Fourteen commits ahead, with part of 0.0.6 implemented |

The second snapshot adds repository locking, storage, dashboard components, streaming agent output and provider quota coordination. References point to the reviewed commits. Later changes on main may have addressed some findings, particularly the quota work. Check the current implementation before scheduling any item.

The review covers repository guidance, the README, architecture and roadmap documents, nine current OpenSpec specifications, relevant proposed changes, Go production and test code, the release workflow and agent contracts. Current specifications and pending deltas have different status.

This was a static review. It traced reachable paths and inspected tests without running the factory, external agents, tests or builds during the analysis. Confirmed defects follow from code paths. Risks identify conditions that still need experimental verification. The review left the working tree unchanged and created no issues or pull requests. Code samples below illustrate boundaries and omit unrelated details.

## 1. Executive summary

### 1.1 Assessment

dumb-factory has a sound technical foundation. The cost of change is rising where several procedures share responsibility for decisions, external effects and the lifetime of a job.

The strongest choices are a single owner of scheduling state, isolated worktrees, bounded concurrency, explicit cancellation, host verification of agent results, human merge authority, fresh checks before consequential operations and substantial tests using local Git repositories. These features require very little infrastructure.

Three areas account for most of the pressure on the design.

1. Publication, review, conflict repair and recovery each hold part of the state of the same PR.
2. Partial completion, cancellation and retries have different meanings at different boundaries.
3. Quota handling and telemetry reach across all workflows. Adding them independently at each call site multiplies the number of paths to test.

| Area | Rating | Assessment |
|---|---:|---|
| Operations | 9/10 | One executable and few prerequisites |
| Idiomatic Go | 8/10 | Good composition of functions and structs |
| Concurrency | 8/10 | Clear scheduler ownership |
| Infrastructure isolation | 6/10 | Runner combines unrelated concerns |
| Business rules | 5/10 | Many decisions are embedded in I/O |
| Workflow orchestration | 6/10 | Local loops are clear, transitions across owners are harder to follow |
| Recovery | 5/10 | External state supports partial reconstruction |
| Testability | 8/10 | Good fixtures, with global substitutions and gaps at component boundaries |
| Extensibility | 6/10 | A new scenario touches several owners |
| Fit for scale | 8/10 | Few heavyweight mechanisms |

**Overall judgement — 7/10.** These are qualitative assessments of maintainability. Incremental changes should deliver most of the benefit while preserving working behavior.

### 1.2 Five priorities

| Order | Change | Expected benefit |
|---:|---|---|
| 1 | Verify repository identity, PR ownership and the completeness of Git results | Prevent unintended external writes |
| 2 | Extract explicit Issue, PR and Release use cases from main | Keep related changes together |
| 3 | Model operation results and transition decisions | Make retries, cancellation, handoff and recovery predictable |
| 4 | Separate decisions from GitHub, Git and subprocess calls | Test rules with small tables of inputs |
| 5 | Separate telemetry, process state and workflow recovery records | Support 0.0.6 and future resume safely |

### 1.3 Orchestration

Use an explicit orchestrator for Issue and PR work, small transition functions for review, repair and quota pauses, reconciliation loops for Features, milestones and orphaned Ready PRs, and scoped cleanup with `defer`. A Chain of Responsibility would obscure the different triggers and guarantees involved in finishing a PR.

## 2. Current architecture

### 2.1 Scale

The counts include comments and blank lines in production Go files.

| Package | 94f6b30 | d01b897 |
|---|---:|---:|
| main | 3,458 | 3,987 |
| internal/runner | 2,616 | 4,345 |
| internal/github | 1,178 | 1,178 |
| internal/git | 377 | 377 |
| internal/config | 358 | 358 |
| internal/hostcmd | 126 | 126 |
| internal/store | — | 2,404 |
| internal/dashboard | — | 835 |
| **Total** | **8,113** | **13,610** |

Tests account for roughly 9.8k and 16.3k lines respectively. In the first snapshot, main and runner contain about 75% of production code. The more important signal is how many unrelated changes affect both packages. Giving storage and the dashboard their own packages was a good move.

### 2.2 Components and dependencies

```mermaid
flowchart TD
    CLI["main.run<br/>CLI · startup · wiring"]
    Pool["pool<br/>scheduler"]
    Worker["issueWorker"]
    Review["reviewLoop"]
    Monitor["mergeMonitor"]
    Repair["conflictRepairer"]
    Resume["conflictReconciler<br/>publishedRepair"]
    Lifecycle["lifecycleManager"]
    Archive["archiveRunner"]

    Config["internal/config"]
    Git["internal/git"]
    GH["internal/github"]
    Runner["internal/runner"]
    Host["internal/hostcmd"]

    CLI --> Config
    CLI --> Pool
    CLI --> Worker
    CLI --> Resume
    CLI --> Lifecycle

    Pool --> Worker
    Pool --> Resume
    Pool --> Lifecycle

    Worker --> Review
    Worker --> Monitor
    Worker --> Repair
    Worker --> Git
    Worker --> Runner

    Review --> Repair
    Review --> Runner
    Monitor --> Repair
    Resume --> Review
    Resume --> Repair
    Resume --> Git

    Lifecycle --> GH
    Lifecycle --> Archive
    Lifecycle --> Monitor
    Archive --> Repair
    Archive --> Git
    Archive --> Runner

    Pool --> GH
    Resume --> GH
    Runner --> Host
    GH --> Host
    Git --> Host

    Host --> GitCLI["git"]
    Host --> GHCLI["gh"]
    Runner --> Agents["claude · agy · codex"]

    Store["internal/store<br/>0.0.6"]
    Dashboard["internal/dashboard<br/>0.0.6"]
    Gate["providerGate<br/>0.0.6"]

    CLI -->|ownership| Store
    CLI --> Gate
    Gate --> Runner
    Dashboard --> Store

    Worker -. planned integration .-> Store
    Store -. snapshots .-> Dashboard
```

This is a procedural modular monolith with elements of ports and adapters. Most application behavior lives in package main. The diagram shows calls and data flow as well as package relationships. Dotted telemetry connections were still pending at the reviewed snapshot.

| Component | Responsibility |
|---|---|
| run | CLI, signals, configuration and composition |
| pool | Selection, assignment and completion |
| issueWorker | One attempt to deliver an issue |
| reviewLoop | Bounded review and fix cycles |
| conflictRepairer | Local merge checks and repairs |
| mergeMonitor | Observe an open PR |
| prRegistry | Prevent duplicate local watchers |
| conflictReconciler | Find conflicting Ready PRs during idle passes |
| publishedRepair | Reconstruct the context of a published branch |
| lifecycleManager | Reconcile Features and milestones |
| archiveRunner | Run the OpenSpec archive procedure |
| WorktreeManager | Allocate and remove worktrees |
| SubprocessCoder and SubprocessReviewer | Run harnesses and validate results |
| providerGate | Admit calls according to provider availability |
| store.Writer | Serialize shared telemetry writes |
| dashboard.Server | Present snapshots to readers |

### 2.3 Startup

The CLI parses flags, sets up slog, validates the slot override, creates a signal-aware context, loads configuration or runs interactive setup, resolves slot count and parses owner/repo. It locates the Git root, creates the runtime directory, prunes Git metadata, constructs workers, the registry and reconcilers, then runs the coordinator and removes the runtime directory on exit.

At d01b897, the process acquires the repository lock before creating the runtime directory or performing discovery. It retains ownership through cleanup. This is the right boundary. The composition root still combines startup operations, dependency construction, policy choices and shutdown.

**Evidence** · [main.go:36–197](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L36-L197) · [main.go:87–126, d01b897](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/main.go#L87-L126)

### 2.4 Issue selection

The scheduler computes free capacity and lists open PRs. A claim can come from GitHub closing references, closing keywords in the PR body or an issue number embedded in the branch name. The scheduler adds active assignments and unexpired failure cooldowns to the exclusion set.

It fetches open issues, removes PRs from REST results and sorts by number. It skips excluded issues, Feature parents and candidates missing a configured label. It combines textual dependencies with native blockers, including cross-repository relationships. It stops looking up blockers when enough candidates have been found.

| Failure | Current response |
|---|---|
| Cannot list PR claims or issues | Abort this dispatch |
| Cannot determine blockers for one issue | Defer that candidate |
| Explicitly unsupported native relationship | Use text references |
| Context canceled | Stop starting workers |
| Pagination limit reached | Return incomplete data error |

Failing closed on claim discovery avoids dispatching duplicate work. A failure confined to one candidate leaves unrelated candidates available.

**Evidence** · [main.go:517–613](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L517-L613) · [issues.go:116–190](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L116-L190) · [issues.go:242–343](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L242-L343) · [issues.go:408–448](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L408-L448) · [pagination.go:66–239](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination.go#L66-L239)

### 2.5 Issue and PR lifecycle

```mermaid
flowchart TD
    Discover["Issue found"]
    Eligible{"Eligible?"}
    Skip["Skip"]
    Claim["Reserve slot and claim issue"]
    Prompt["Build prompt"]
    Prepare["Create worktree"]
    Code["Run coder"]
    Verify["Verify checkout and supplied PR"]
    Gate{"Merges cleanly with main?"}
    Repair["Repair conflict"]
    Published{"PR already open?"}
    Publish["Push and create PR"]
    Register["Register watcher"]
    ReviewEnabled{"Reviewer enabled?"}

    Review["Review verified SHA"]
    Verdict{"Verdict"}
    Fix["Fix and push"]
    Ready["Recheck and mark Ready"]
    Monitor["Watch PR"]
    State{"PR state"}
    Conflict["Verify ownership and repair"]
    Escalate["Hand off to human"]
    Merged["Merged"]
    Failed["Failure"]
    Cancel["Cancellation"]
    Cleanup["Release registration and clean up"]
    Finish["workerDone frees slot"]

    Discover --> Eligible
    Eligible -->|No| Skip
    Eligible -->|Yes| Claim
    Claim --> Prompt --> Prepare --> Code
    Code -->|Success| Verify
    Code -->|Error| Failed
    Verify --> Gate
    Verify -->|Error| Failed
    Gate -->|Conflict| Repair
    Repair -->|Repaired| Gate
    Repair -->|Unsafe| Failed
    Gate -->|Yes| Published
    Published -->|No| Publish
    Published -->|Yes| Register
    Publish --> Register
    Register --> ReviewEnabled
    ReviewEnabled -->|No| Monitor
    ReviewEnabled -->|Yes| Review
    Review --> Verdict
    Verdict -->|Approve| Ready
    Verdict -->|Request changes| Fix
    Fix --> Review
    Verdict -->|Limit or error| Escalate
    Ready --> Monitor
    Monitor --> State
    State -->|Open| Monitor
    State -->|Unknown| Monitor
    State -->|Conflict| Conflict
    Conflict -->|With review| Review
    Conflict -->|Without review| Monitor
    Conflict -->|Unsafe| Escalate
    State -->|Merged| Merged
    State -->|Closed| Failed

    Merged --> Cleanup
    Failed --> Cleanup
    Escalate --> Cleanup
    Cancel --> Cleanup
    Cleanup --> Finish
```

The diagram shows the main transitions. Individual steps also check cancellation and have technical failure paths.

**Workspace.** WorktreeManager serializes its metadata operations, fetches origin/main, removes an existing worktree with the same name if necessary and prepares a detached checkout. The primary checkout remains available to the operator. Local HEAD is a fallback when origin/main does not exist, as allowed by runtime-workspace.

**Implementation.** The worker reads the workflow skill, appends the issue and milestone details and invokes the selected coder. It validates structured JSON. The host checks Git independently before granting permission to publish.

**Publication.** A local branch goes through host push and PR creation. A supplied URL is a hint. The host verifies the configured repository, open state, main base, same-repository head, branch, SHA and Draft status when review is configured. Both paths check mergeability. Agent attribution on host-created PRs is best-effort.

**Automated review.** Each round checks conflicts and verifies that the clean local HEAD matches the published Draft. The worker builds a fresh prompt, runs the reviewer, verifies the SHA again and posts the round comment. Approval triggers a final conflict check and another head check before Ready. Repair after approval repeats review on the new SHA. A change request with remaining budget invokes the coder in the same worktree, pushes fixes and advances the round. Exhaustion leaves a Draft for a human.

**Monitoring.** The monitor handles terminal state first.

| Observation | Action |
|---|---|
| Merged | Succeed |
| Closed without merge | Fail the attempt |
| Unknown mergeability or read error | Retry with backoff |
| Open and mergeable | Keep polling |
| Conflict | Verify ownership and try recovery |
| Conflict with a human hold | Wait without repair |
| Cancellation | Stop waiting |

This is a small state machine expressed as a Go loop and switch. That implementation fits the problem.

**Conflict repair.** Technical merge checks have up to three attempts. A repairer has a separate default budget of three fixes. The host checks an exact commit pair with git merge-tree, verifies any published head before repair and requires the new commit to descend from both the old head and the base. It checks markers and completed OpenSpec tasks before a non-forced push. With review enabled, a confirmed conflict on a Ready PR first returns it to Draft, then requires review of the repaired head. Recovery without an active worker uses a separate worktree.

**Evidence** · [worktree.go:135–171](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/git/worktree.go#L135-L171) · [runtime-workspace](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/runtime-workspace/spec.md) · [main.go:646–710](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L646-L710) · [coder.go:111–207](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/coder.go#L111-L207) · [identity.go:69–110](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/identity.go#L69-L110) · [publish.go:72–150](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go#L72-L150) · [review_loop.go:104–224](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L104-L224) · [merge_monitor.go:116–242](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor.go#L116-L242) · [conflict.go:151–321](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go#L151-L321)

### 2.6 Attempt completion

| Result | Meaning | Single batch | Continuous cooldown |
|---|---|---|---|
| workMerged | Merged PR | Success | No |
| workHandoff | Normal review-limit handoff | Success | No |
| workEscalated | Technical escalation | Failure | No |
| workFailed | Other failure, including unmerged closure | Failure | Yes |

Several cancellation paths return workFailed. The coordinator consults the shared context when it receives the result, creating the ambiguity in A04.

The host normally adds a closing keyword to the PR body. GitHub handles issue closure. A merged PR and a closed issue are independently observed facts. A link can be missing or closure can lag.

**Evidence** · [main.go:646–809](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L646-L809)

### 2.7 Features, milestones and OpenSpec

```mermaid
flowchart TD
    Idle["Idle reconciliation"]
    FeatureFlag{"auto_close_features?"}
    LoadIssues["Load open and closed issues"]
    Children["Checklist + Part of + subIssues"]
    Complete{"At least one child and all closed?"}
    CloseFeature["Comment and close Feature"]

    MilestoneFlag{"auto_close_milestone?"}
    ListMS["Load release/* milestones"]
    Eligible{"Open=0, Closed>0,<br/>cooldown expired?"}
    ArchiveFlag{"auto_archive_openspec?"}
    References["Identify OpenSpec changes"]
    Active{"Active changes<br/>on origin/main?"}
    Existing{"Archive PR open?"}
    Archive["Named worktree and archive coder"]
    Publish["Publish archive PR"]
    Wait["Wait and handle conflicts"]
    Merged{"Merged?"}
    Verify["Refresh milestone, issues and origin/main"]
    Valid{"Still eligible?"}
    CloseMS["Close milestone"]
    Defer["Leave open"]
    Cooldown["Record failure and cooldown"]
    End["Finish pass"]

    Idle --> FeatureFlag
    FeatureFlag -->|Yes| LoadIssues --> Children --> Complete
    Complete -->|Yes| CloseFeature --> MilestoneFlag
    Complete -->|No| MilestoneFlag
    FeatureFlag -->|No| MilestoneFlag

    MilestoneFlag -->|No| End
    MilestoneFlag -->|Yes| ListMS --> Eligible
    Eligible -->|No| Defer
    Eligible -->|Yes| ArchiveFlag
    ArchiveFlag -->|No| Verify
    ArchiveFlag -->|Yes| References --> Active
    Active -->|No| Verify
    Active -->|Yes| Existing
    Existing -->|Yes| Wait
    Existing -->|No| Archive --> Publish --> Wait
    Wait --> Merged
    Merged -->|No| Cooldown
    Merged -->|Yes| Verify
    Verify --> Valid
    Valid -->|Yes| CloseMS --> End
    Valid -->|No| Defer
    Defer --> End
    Cooldown --> End
```

**Feature.** The reconciler combines checklist references, reverse “Part of” references and native sub-issues. It requires at least one local child, all local children confirmed closed and no open foreign sub-issues. A missing local child blocks closure. An unsupported native connection allows a textual fallback. A failed supported connection blocks the decision.

**Milestone.** The first filter selects open release/* milestones with no open issues, at least one closed issue and no active cooldown. It then reconciles each eligible milestone independently.

**Archive.** With both milestone closure and archiving enabled, the reconciler reads milestone issues, extracts references from the description and Feature bodies, refreshes origin/main and checks directories using git ls-tree. For active changes, it looks for an existing archive PR before invoking the archive coder. It waits for merge, refreshes milestone data and issue pages, verifies that original and newly referenced changes are absent, and checks eligibility again immediately before closure. A failed archive leaves the milestone open with a cooldown. Rechecking after a potentially long wait is a particularly strong design choice.

Archive PRs rely on human review. They skip the automated Issue review loop. The archive worktree is released after publication, before waiting for merge. Subsequent repair uses another checkout. An Issue worker normally keeps its worktree and slot throughout the wait.

**Evidence** · [lifecycle.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go) · [lifecycle.go:127–211](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L127-L211) · [lifecycle.go:232–271](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L232-L271) · [lifecycle.go:283–370](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L283-L370)

### 2.8 Workers and idle automation

```mermaid
sequenceDiagram
    participant P as Coordinator
    participant W1 as Worker 1
    participant W2 as Worker 2
    participant GH as GitHub
    participant RC as Conflict reconciler
    participant LC as Release lifecycle
    participant A as Archive runner

    P->>GH: Claims and available issues
    P->>W1: Issue 10
    P->>W2: Issue 11

    par First worker
        W1->>GH: Create PR
        W1->>GH: Wait for merge
        W1->>W1: Release registration and clean up
        W1-->>P: workerDone
    and Second worker
        W2->>GH: Create PR and run review
        W2->>GH: Wait for outcome
    end

    P->>P: Free first slot
    P->>GH: Look for another issue

    W2->>W2: Cleanup
    W2-->>P: workerDone
    P->>P: Free second slot

    alt Continuous mode
        P->>GH: Discovery
        GH-->>P: No eligible issues
    else Once mode
        P->>P: Batch drained
    end

    P->>RC: Check Ready PRs
    RC->>GH: Find conflicts
    RC-->>P: changed / failed

    P->>LC: Reconcile
    LC->>GH: Check Features
    LC->>GH: Check milestones

    opt Archive required
        LC->>A: Prepare archive PR
        A->>GH: Publish PR
        A->>A: Cleanup
        A-->>LC: PR URL
        LC->>GH: Wait for merge
        LC->>GH: Recheck eligibility
    end

    LC->>GH: Close eligible milestone
    LC-->>P: changed / failed
```

Continuous mode requires successful discovery, no new assignments and no active workers. A single batch drains its workers and runs exactly one idle pass after successful discovery, including an empty batch. Failed discovery skips idle work. A worker failure within a successfully discovered batch does not by itself suppress the idle pass.

The coordinator runs conflict reconciliation first and optional release reconciliation second. The combined result accumulates both changes and failures. One failed reconciler can leave independent work eligible. Cancellation stops further steps. In continuous mode, a change prompts immediate rediscovery.

**Evidence** · [main.go:397–462](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L397-L462) · [main.go:489–513](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L489-L513)

### 2.9 Trigger map

| Action | Trigger | Owner |
|---|---|---|
| Discover work | Free slot and dispatch allowed | pool |
| Claim issue | Assignment decision | pool |
| Prepare checkout | Attempt starts | issueWorker |
| Invoke coder | Prompt and workspace ready | issueWorker |
| Publish PR | Coder success and verified preconditions | issueWorker or archiveRunner |
| Review | Reviewer configured for Issue PR | reviewLoop |
| Fix | Change request with remaining budget | reviewLoop |
| Repair | Locally confirmed conflict | conflictRepairer |
| Mark Ready | Approval for current verified SHA | reviewLoop |
| Stop watching | Terminal state, escalation or cancellation | mergeMonitor |
| Release PR registration | Exit watched scope | deferred release |
| Remove Issue checkout | Worker returns | deferred cleanup |
| Free slot | Receive workerDone | pool |
| Start issue cooldown | Plain failure in continuous mode | pool |
| Close ordinary issue | External PR closing relationship | GitHub |
| Revisit Ready PRs | Idle pass | conflictReconciler |
| Check Features | Idle pass and feature flag | lifecycleManager |
| Check milestones | Idle pass and milestone flag | lifecycleManager |
| Invoke archive coder | Eligible milestone, active changes, no existing archive PR | archiveRunner |
| Release archive checkout | Return from archive publication | archiveRunner |
| Close milestone | Fresh eligibility confirmed | lifecycleManager |
| Publish release | Milestone or tag event | GitHub Actions |
| Remove runtime directory | Process shutdown | run |

## 3. Domain model and boundaries

### 3.1 Subject

The factory automates development work while retaining human control of integration. It decides which tasks can start, who owns an attempt, whether a result is trustworthy, whether publication is safe, when to repair or stop and when a larger unit of work is complete. Git, GitHub and agent CLIs supply evidence and carry out actions.

### 3.2 Domain map

| Area | Classification | Reason |
|---|---|---|
| Selection and scheduling | Core | Controls admission and order |
| Issue delivery | Core | Main user workflow |
| PR acceptance and recovery | Core | Publication, review, repair and human authority |
| Release lifecycle | Supporting | Feature and milestone completion |
| OpenSpec archiving | Supporting | Specialized release work |
| Agent execution | Supporting and generic | Runs the chosen executor |
| Workspaces | Generic | Technical resources |
| Ownership | Generic | Process exclusivity |
| Telemetry | Generic | History and observations |
| CLI and dashboard | Presentation | Operator views |

Three logical boundaries are sufficient. Review and conflict recovery share PR identity and safety rules. Separate bounded contexts for each would require additional coordination.

```mermaid
flowchart LR
    Scheduling["Scheduling<br/>Selection and admission"]
    Delivery["Delivery<br/>Issues and PRs"]
    Release["Release<br/>Feature, Milestone, OpenSpec"]

    Scheduling -->|Assignment| Delivery
    Delivery -->|Attempt result| Scheduling

    Scheduling -->|Idle reconciliation| Release
    Release -->|Archive PR operations| Delivery

    Agents["Agent execution"]
    Workspace["Workspace"]
    GitHub["GitHub"]
    Telemetry["Telemetry"]

    Delivery --> Agents
    Delivery --> Workspace
    Delivery --> GitHub
    Scheduling --> GitHub
    Release --> GitHub
    Release --> Workspace

    Scheduling -.-> Telemetry
    Delivery -.-> Telemetry
    Release -.-> Telemetry
```

### 3.3 Shared vocabulary

| Term | Meaning |
|---|---|
| Repository | Target GitHub identity |
| Issue | External unit of work |
| Candidate | Issue under consideration |
| Eligible issue | Candidate that passes required policies |
| Claim | Evidence that prevents another assignment |
| Assignment | Issue allocated to a specific slot |
| Slot | Unit of concurrency |
| Attempt | One effort to complete work |
| Run | Observable workflow execution with an ID |
| Worktree | Checkout used by an attempt |
| Published PR | Verified existing pull request |
| Review round | Logical assessment of a specific SHA |
| Repair attempt | One attempt to resolve a conflict |
| Handoff | Expected transfer to a human |
| Escalation | Transfer due to a technical or substantive problem |
| Cooldown | Temporary exclusion from selection |
| Provider pause | Provider cannot accept new calls for a time |
| Reconciliation | Compare observed and desired state |
| Checkpoint | Confirmed point from which execution can safely continue |

Separate the lifetime of a slot from its worker, an issue from its attempts and a PR from its watcher. Retrying an interrupted call can belong to the same round. A provider pause need not end an attempt. A telemetry status conveys no permission to mutate a PR.

### 3.4 Entities and values

GitHub owns the Issue. A snapshot with repository-scoped identity is sufficient locally.

```go
type IssueID struct {
    Repo   string
    Number int
}
```

A PR number is scoped to a repository. The SHA identifies the version under consideration. Using separate types prevents confusing a URL, a branch and the reviewed commit.

```go
type PRRef struct {
    Repo   string
    Number int
}

type PRHead struct {
    Branch string
    SHA    string
}
```

github.PRExpectation, VerifiedCheckout and PRSnapshot already capture parts of this model. The factory owns the execution attempt.

```go
type Attempt struct {
    ID    string
    Issue IssueID
    Slot  int
}
```

Keep dependencies such as loggers, clients and workspace managers out of these values. Introduce RepositoryID, PRRef, PRHead, ReviewDecision, RepairBudget, AttemptResult, MilestoneEligibility or ProviderID when a type prevents invalid combinations. Wrapping every primitive would add noise.

### 3.5 Consistency boundaries

| Boundary | Invariant | Owner |
|---|---|---|
| Schedule | One assignment per slot, unique active issues, capacity respected | Coordinator |
| Issue attempt | One executor, scoped resource release | Issue workflow |
| PR execution | Verified branch and head, bounded review and repair | PR workflow |
| Provider availability | One recovery probe, shared pause | Pause coordinator |
| Release decision | Close only after all required checks | Release reconciler |
| Telemetry | Serialized writes and consistent views | Store writer |

Treat these as ownership boundaries. A local aggregate containing the entire repository, milestones, Features, issues and PRs would imply atomicity across external systems that the factory cannot provide.

### 3.6 Domain and application services

Domain decisions can be small functions without subprocesses, logging, clocks, files or goroutines.

```go
func EligibleIssue(i Candidate, policy SelectionPolicy) bool
func DecideReview(s ReviewState, verdict Verdict) ReviewAction
func DecideConflict(s ConflictState) ConflictAction
func FeatureComplete(children []ChildState) bool
func MilestoneEligible(m MilestoneState) bool
```

Application services gather evidence and own execution lifetimes.

```go
func (s *Scheduler) Run(ctx context.Context) Report
func (w *IssueWorkflow) Run(ctx context.Context, a Assignment) Result
func (p *PullWorkflow) Monitor(ctx context.Context, pr PRRef) Result
func (r *Reconciler) Reconcile(ctx context.Context) PassResult
```

### 3.7 Transactions and consistency

No transaction spans the filesystem, local refs, remote Git, GitHub, agent providers and telemetry. Check preconditions, perform one external action, classify its outcome, reread the affected state when uncertain and continue only when safe. For example, a timeout from PR creation can follow a successful write. Look up the expected repository, branch and head before considering another creation attempt.

## 4. Architecture findings

### 4.1 Classification

A defect has a reachable incorrect outcome. A risk depends on conditions that warrant further verification. An improvement reduces the cost of changing working code. Pending work belongs to an active proposal. Estimates include tests for an engineer familiar with the project. S means up to one day, M one to three days, L three to seven days and XL more than a week, preferably split. No Critical defect was established by this static review.

### 4.2 Findings at a glance

| ID | Finding | Type | Priority | Effort |
|---|---|---|---|---|
| A01 | Checkout identity is not verified at startup | Defect | High | M |
| A02 | Git read errors can look like missing files | Defect | High | M |
| A03 | Incomplete GitHub data can pass as complete | Defect | High | M |
| A04 | Cancellation can hide an earlier failure | Defect | High | M |
| A05 | Idle repair has incomplete ownership checks | Risk | High | M |
| A06 | PR state and repair budgets have multiple owners | Risk | High | L |
| A07 | External writes can have unknown outcomes | Risk | High | L |
| A08 | Interrupted Draft reviews lack complete recovery | Limitation | High | XL |
| A09 | Single-batch summary precedes cleanup | Defect | Medium | S |
| A10 | Long lifecycle operations block scheduling | Risk | Medium | L |
| A11 | Archive PR discovery is ambiguous | Risk | High | M |
| A12 | Package main has too many reasons to change | Improvement | Medium | L |
| A13 | Runner combines unrelated responsibilities | Improvement | Medium | L |
| A14 | Issue selection mixes rules with GitHub I/O | Improvement | Medium | M |
| A15 | Agent configuration and construction are duplicated | Improvement | Medium | M |
| A16 | Mutable package globals constrain tests | Risk | Medium | M |
| A17 | The worktree mutex covers only some shared Git mutations | Risk | Medium | M |
| A18 | Review write failures have inconsistent effects | Risk | Medium | M |
| A19 | A final telemetry update can be lost | Risk at d01b897 | High | M |
| A20 | Provider pause integration is incomplete | Pending at d01b897 | High | L |
| A21 | Pass-local state lives on the lifecycle manager | Improvement | Medium | S |
| A22 | Telemetry publication cost grows with run history | Risk at d01b897 | Low | M |

### A01. Checkout identity is not verified at startup

**High · Defect · M**

**Evidence** · [main.go:85–108](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L85-L108) · [main.go:940–947](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L940-L947) · [lifecycle.go:568–571](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L568-L571) · [lifecycle.go:631–637](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L631-L637) · [identity.go:213–243](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/identity.go#L213-L243)

**Scenario and cause.** Configuration selects GitHub repository A while the working directory selects local checkout B. gitRepoRoot even falls back to the current directory after a Git error. Publication checks origin, but the release reconciler can look for A's referenced changes on B's origin/main, see none and close A's milestone. Repository identity is a process invariant.

**Recommendation.** Create a verified repository scope before discovery or lifecycle work. Validate the repository name, checkout and fetch identity, plus push targets where applicable. Keep publication checks because the checkout can change after startup.

```go
type Repository struct {
    Name string
    Root string
}
```

**Alternative.** Checking identity at every lifecycle call costs more and leaves future paths easy to miss.

**Refactoring risk.** Characterize custom remotes and local checkout fixtures first.

### A02. Git read errors can look like missing files

**High · Defect · M**

**Evidence** · [mergeability.go:199–286](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/mergeability.go#L199-L286)

**Scenario and cause.** showFile treats any git show failure other than parent cancellation as absence. A command timeout or unreadable object can bypass validation. The task comparison also catches done changing to open but misses an item removed entirely. A repair can drop one completed line while preserving the other and still pass.

```go
out, err := gitRunner(ctx, workDir, "show", rev+":"+p)

if cerr := ctx.Err(); cerr != nil {
    return "", false, fmt.Errorf("verify resolution: %w", cerr)
}

if err != nil {
    return "", false, nil
}
```

**Recommendation.** Distinguish confirmed absence from read failure by checking the path separately and propagating object errors. Treat a missing completed item in a surviving file as ambiguous unless its move is verified. Define valid task moves during archive explicitly.

```go
type FileState struct {
    Exists  bool
    Content string
}

func ReadTrackedFile(
    ctx context.Context,
    revision string,
    path string,
) (FileState, error)
```

**Alternative.** Hand off any conflict that moves OpenSpec task files.

**Refactoring risk.** An overly strict rule can block legitimate renames and archives.

### A03. Incomplete GitHub data can pass as complete

**High · Defect · M**

**Evidence** · [pagination.go:66–93](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination.go#L66-L93) · [pagination.go:157–167](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination.go#L157-L167) · [pagination.go:221–237](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination.go#L221-L237) · [issues.go:223–234](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L223-L234) · [issues.go:242–306](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L242-L306)

**Scenario and cause.** Value fields turn missing pageInfo into a false final-page signal. A missing first-page closingIssuesReferences connection can appear empty. Empty successful REST output or JSON null can also end a listing. Missing nodes may conceal a blocker, an open claim or an unfinished child.

```go
pageInfo{
    HasNextPage: false,
    EndCursor:   "",
}
```

**Recommendation.** Represent presence explicitly and validate required fields, including pagination metadata. Return ErrIncomplete on malformed results. Accept an explicitly empty array. Reserve text-only fallback for an explicitly unsupported relationship.

```go
type connection[T any] struct {
    PageInfo *pageInfo `json:"pageInfo"`
    Nodes    *[]T      `json:"nodes"`
}
```

**Alternative.** Start with critical claim, blocker and child connections only.

**Refactoring risk.** Some fixtures will need realistic required fields.

### A04. Cancellation can hide an earlier failure

**High · Defect · M**

**Evidence** · [main.go:372–395](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L372-L395) · [main.go:646–809](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L646-L809) · [once_exit_test.go:149–175](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/once_exit_test.go#L149-L175)

**Scenario and cause.** A worker can enqueue a genuine error before SIGTERM. If the coordinator reads it after cancellation, its check of the shared context suppresses the failure and a single batch can exit successfully. The problem is deciding the cause at receive time.

```go
canceled := ctx.Err() != nil

switch {
case !d.result.failed():
    report.succeeded++
case !canceled:
    report.failed++
}
```

**Recommendation.** Classify completion at the source. Keep a distinct canceled outcome and aggregate it without erasing prior failures. Preserve the documented exit codes.

```go
type Outcome uint8

const (
    OutcomeUnknown Outcome = iota
    Merged
    HandedOff
    Escalated
    Failed
    Canceled
)
```

```go
switch result.Outcome {
case Merged, HandedOff:
    report.Succeeded++
case Failed, Escalated:
    report.Failed++
case Canceled:
    report.Canceled++
}
```

**Alternative.** Attach a cancellation flag to workerDone.

**Refactoring risk.** Flags allow contradictory states. Distinguish a command timeout from simultaneous shutdown.

### A05. Idle repair has incomplete ownership checks

**High · Risk · M**

**Evidence** · [conflict_resume.go:270–310](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L270-L310) · [conflict_resume.go:315–397](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L315-L397) · [conflict_resume.go:161–229](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L161-L229) · [merge_monitor_test.go:383–430](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor_test.go#L383-L430)

**Scenario and cause.** tracked checks the initial listing. candidate applies fewer checks to a fresh snapshot, including no repeat check of the agent label. The listed branch and SHA are not explicitly compared with the refreshed values. A human can change the PR between reads. PrepareBranch protects local commits but cannot establish who authored a new remote head after restart.

**Recommendation.** Recheck all relevant signals before GitHub mutations and push. Distinguish allowed, temporarily unknown, externally changed, human intervention and terminal outcomes.

```go
func CanRepair(
    expected Ownership,
    current PRSnapshot,
) RepairDecision
```

**Alternative.** Observe only after restart when ownership cannot be proven. This needs specification agreement.

**Refactoring risk.** Strict checks may prevent recovery of older Ready PRs without checkpoints.

### A06. PR state and repair budgets have multiple owners

**High · Risk · L**

**Evidence** · [conflict.go:78–123](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go#L78-L123) · [conflict_resume.go:112–153](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L112-L153) · [conflict_resume.go:220–229](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L220-L229) · [conflict_resume.go:239–256](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L239-L256) · [lifecycle.go:717–750](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L717-L750) · [merge_monitor.go:246–293](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor.go#L246-L293) · [docs/architecture.md:261–269](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/docs/architecture.md#L261-L269)

**Scenario and cause.** conflictRepairer.repairs, publishedRepair.used, conflictReconciler.attempted, mergeMonitor.head, reviewLoop.escalation, reviewLoop.writeFailed and prRegistry.active each hold part of execution state. An archive can spend repairs before publication, release its worktree and start monitoring with an unrelated counter. The documented branch budget can reset.

**Recommendation.** Give the executing PR workflow ownership of the expected head and separate budgets. Pass state explicitly across publication and monitoring. Specify whether the limit applies per attempt, branch, in-process PR or across restarts before persisting it.

```go
type RepairBudget struct {
    Limit int
    Used  int
}

type PRExecution struct {
    PR       PRRef
    Head     PRHead
    Repairs  RepairBudget
    Review   ReviewState
}
```

**Alternative.** Use a process-wide budget registry.

**Refactoring risk.** Extra shared mutable state and accidental coupling of review and repair limits.

### A07. External writes can have unknown outcomes

**High · Risk · L**

**Evidence** · [publish.go:93–149](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go#L93-L149) · [review_loop.go:175–210](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L175-L210) · [review_loop.go:267–305](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L267-L305) · [lifecycle.go:507–525](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L507-L525) · [hostcmd.go:55–93](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/hostcmd/hostcmd.go#L55-L93)

**Scenario and cause.** A push can succeed before PR creation fails. A PR, comment, Ready transition or milestone closure can succeed even when the response is lost. Treating every command error as a rejected write can repeat comments, invoke another coder or generate an unnecessary escalation.

**Recommendation.** Distinguish confirmed success, confirmed rejection and unknown outcome for important writes. On uncertainty, perform bounded reads of the expected postcondition before retrying.

```go
type WriteState uint8

const (
    WriteUnknown WriteState = iota
    WriteConfirmed
    WriteRejected
)
```

**Alternative.** Keep the existing error type and implement postcondition checks inside each operation. This is sufficient at current scale.

**Refactoring risk.** Verify repository, branch, SHA and operation identity to avoid adopting another actor's changes.

### A08. Interrupted Draft reviews lack complete recovery

**High · Limitation · XL**

**Evidence** · [conflict_resume.go:304–310](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L304-L310) · [issues.go:242–343](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L242-L343) · [review_loop.go:104–224](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L104-L224) · [resume-pr-review](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/openspec/changes/resume-pr-review/specs/pr-review-resume/spec.md)

**Scenario and cause.** After a change request is posted, the process can exit before the fix. The open PR still claims the issue and the Ready reconciler skips Drafts. An operator must intervene. The resume-pr-review proposal at d01b897 addresses this gap.

**Recommendation.** Require explicit admission and verified history. Keep a durable record outside disposable worktrees. In addition to this minimal shape, retain evidence of completed actions, ownership and any findings needed to continue. Only resume the first safe unconfirmed step.

```go
type ReviewCheckpoint struct {
    Version     int
    PR          PRRef
    Issue       int
    HeadSHA     string
    Round       int
    MaxRounds   int
    PendingStep Step
}
```

**Alternative.** Reconstruct from GitHub comments if history is provably complete and trustworthy.

**Refactoring risk.** An unsafe restart may replay a push or modify human changes. Stabilize the PR workflow first.

### A09. Single-batch summary precedes cleanup

**Medium · Defect · S**

**Evidence** · [main.go:101–107](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L101-L107) · [main.go:402–425](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L402-L425) · [main.go:468–486](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L468-L486) · [once_exit_test.go:120–138](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/once_exit_test.go#L120-L138)

**Scenario and cause.** pool.run logs the final summary before deferred wm.Close logs its result. The README promises the line below will be last. The existing assertion checks the pool's output rather than the whole CLI.

```text
completed single-batch run (--once); exiting
```

**Recommendation.** Return a structured report and have the CLI print it after shutdown diagnostics. Keep protective defers for exceptional exits. This overlaps D4.3.

```go
report := app.Run(ctx)
app.Shutdown()
printFinalReport(logger, report)
return report.ExitCode()
```

**Alternative.** Register a final reporting defer first so it runs last.

**Refactoring risk.** Avoid duplicate reports on startup failure and cancellation.

### A10. Long lifecycle operations block scheduling

**Medium · Risk · L**

**Evidence** · [main.go:434–439](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L434-L439) · [lifecycle.go:507–525](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L507-L525) · [lifecycle.go:591–626](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L591-L626) · [conflict_resume.go:278–299](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L278-L299)

**Scenario and cause.** An archive PR can wait hours for a human while new work arrives for another release. Slots are free but the coordinator is inside waitForArchiveMerge. Four sequential reads of unknown mergeability can add 5 + 10 + 20 seconds per Ready PR, excluding network time.

**Recommendation.** Keep the documented synchronous behavior for now. Make waiting explicit. If overlapping releases become necessary, let later reconciliation passes revisit pending archive PRs.

```go
type ArchiveStatus struct {
    PR      PRRef
    Pending bool
    Merged  bool
}
```

**Alternative.** Run a separate archive goroutine.

**Refactoring risk.** Requires new synchronization, capacity rules and Git coordination. Specify idle and single-batch semantics first.

### A11. Archive PR discovery is ambiguous

**High · Risk · M**

**Evidence** · [internal/github/lifecycle.go:231–258](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/lifecycle.go#L231-L258) · [lifecycle.go:248–267](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L248-L267) · [lifecycle.go:591–626](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L591-L626) · [conflict_resume.go:103–105](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go#L103-L105) · [lifecycle_test.go:353–371](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle_test.go#L353-L371)

**Scenario and cause.** FindOpenArchivePR filters the branch and partially checks the source repository. Missing head repository data can pass, the base and milestone are unchecked and isArchiveBranch accepts a prefix without parsing the number. The monitor primarily checks identity on conflicts. Lookup also follows the zero-open-count filter. If the API counts an attached open archive PR, reuse may be unreachable until closure. Verify that hypothesis with realistic captured responses. The fake currently supplies an eligible milestone independently.

**Recommendation.** Return verified PR facts instead of a URL alone. Distinguish admission of a new archive from observing one already in progress.

```go
type ArchivePR struct {
    Ref       PRRef
    Head      PRHead
    Base      string
    Milestone int
}
```

**Alternative.** Extend FetchPRSnapshot with the missing evidence.

**Refactoring risk.** Older PRs with incomplete metadata may require operator review.

### A12. Package main has too many reasons to change

**Medium · Improvement · L**

**Evidence** · [main.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go) · [lifecycle.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go) · [review_loop.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go) · [merge_monitor.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor.go) · [conflict.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go) · [conflict_resume.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_resume.go)

**Scenario and cause.** CLI, scheduling, agent configuration, review, recovery, release automation, quotas, final reporting and telemetry all converge in the root package. The 947-line main.go is a symptom. issueWorker.run mixes the use case with concrete adapters.

**Recommendation.** Group files by scenario in place, then extract stable boundaries into factory, delivery and release.

**Alternative.** Keep smaller files in main as a first step.

**Refactoring risk.** Premature package extraction exports too much surface and creates interfaces solely to satisfy imports.

### A13. Runner combines unrelated responsibilities

**Medium · Improvement · L**

**Evidence** · [coder.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/coder.go) · [reviewer.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/reviewer.go) · [harness.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/harness.go) · [identity.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/identity.go) · [publish.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go) · [mergeability.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/mergeability.go) · [pr_watcher.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/pr_watcher.go)

**Scenario and cause.** Coder, reviewer, harness decoding, checkout identity, push, PR creation, labels, formatting and monitoring share one package. mergeability.go both examines local Git objects and decodes remote PR snapshots. Streaming, quotas, metrics and pause coordination add pressure in 0.0.6.

**Recommendation.** Keep harnesses in runner. Move checkout and ancestry to git, remote operations to github, and publication policy, review and waiting to delivery.

**Alternative.** Organize files inside runner first.

**Refactoring risk.** Mechanical moves can introduce import cycles. Define operations and input types first.

### A14. Issue selection mixes rules with GitHub I/O

**Medium · Improvement · M**

**Evidence** · [issues.go:116–190](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L116-L190)

**Scenario and cause.** NextWorkableIssues loads data, filters it, queries blockers, handles errors, logs decisions and limits output. Adding milestone preference or label priority currently requires modifying the GitHub adapter and scripting external responses.

**Recommendation.** Keep reads in the adapter and apply rules in scheduling. Check cheap exclusions before requesting blockers. Stop once slots are filled.

```go
func DecideCandidate(c Candidate) Decision {
    switch {
    case c.Active || c.Claimed:
        return SkipClaimed
    case c.OnCooldown:
        return SkipCooldown
    case c.Feature:
        return SkipParent
    case !c.LabelMatches:
        return SkipLabel
    case !c.BlockersKnown:
        return DeferUnknown
    case c.Blocked:
        return SkipBlocked
    default:
        return Select
    }
}
```

**Alternative.** Extract ranking alone.

**Refactoring risk.** Eager dependency loading would increase API calls.

### A15. Agent configuration and construction are duplicated

**Medium · Improvement · M**

**Evidence** · [config.go:63–149](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/config/config.go#L63-L149) · [harness.go:20–63](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/harness.go#L20-L63) · [coder.go:91–141](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/coder.go#L91-L141) · [reviewer.go:93–138](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/reviewer.go#L93-L138) · [main.go:857–910](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L857-L910) · [lifecycle.go:760–770](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L760-L770) · [review_loop.go:140–143](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L140-L143)

**Scenario and cause.** config.knownProvider and runner.normalizeProvider have different fallbacks, including .exe handling. Issue and archive coder construction repeat settings. The review loop contains Antigravity-specific evidence preparation.

**Recommendation.** Resolve effective settings once and use a shared constructor. Keep provider-specific evidence near the adapter or a dedicated preparer.

```go
type Agents struct {
    Coder    AgentSettings
    Reviewer AgentSettings
    LogDir   string
}

func (a Agents) NewCoder(run RunInfo) runner.Coder
func (a Agents) NewReviewer(run RunInfo) runner.Reviewer
```

**Alternative.** Start with a shared newSubprocessCoder function.

**Refactoring risk.** Preserve legacy string configs, custom executables, agy normalization and read-only review permissions.

### A16. Mutable package globals constrain tests

**Medium · Risk · M**

**Evidence** · [issues.go:96](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/issues.go#L96) · [publish.go:19–22](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go#L19-L22) · [mergeability.go:77–80](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/mergeability.go#L77-L80) · [publish_test.go:30–40](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish_test.go#L30-L40) · [pagination_test.go:18–25](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination_test.go#L18-L25)

**Scenario and cause.** Tests temporarily replace command functions and a conflict exit classifier. Cleanup restores the originals, but future parallel tests can interfere or race.

```go
var ghRunner = hostcmd.GH
var gitRunner = hostcmd.Git
```

**Recommendation.** Use an instance-owned function field. A production constructor supplies hostcmd.GH and tests supply independent clients.

```go
type Client struct {
    Run func(context.Context, ...string) (string, error)
}

func (c Client) ListOpenPRs(
    ctx context.Context,
    repo string,
) ([]PullRequest, error)
```

**Alternative.** A one-method transport interface is useful with multiple implementations.

**Refactoring risk.** Migrate one family of operations at a time to limit mechanical churn.

**Phase 4.5 S3b.** Delivery passes a PR-write client to escalation handlers, Git worktree managers own their cleanup context factory, and harness runs use invocation-local commands and bounds with constant production limits. Parallel tests exercise distinct clients, cleanup contexts and capture limits.

### A17. The worktree mutex covers only some shared Git mutations

**Medium · Risk · M**

**Evidence** · [worktree.go:37–43](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/git/worktree.go#L37-L43) · [worktree.go:148–171](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/git/worktree.go#L148-L171) · [publish.go:58–66](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/runner/publish.go#L58-L66) · [conflict.go:229–245](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go#L229-L245)

**Scenario and cause.** At review time, WorktreeManager serialized its own fetch and worktree changes, while SyncOriginMain fetched outside that mutex. Workers shared refs and an object database, so one worker preparing a checkout could race another refreshing main before Ready. Ref updates could fail transiently or checks could observe different bases.

**Recommendation.** Centralize refresh per local repository and return the exact SHA to use downstream. Serialize only overlapping mutations.

```go
func (r *Repository) RefreshMain(
    ctx context.Context,
) (CommitID, error)
```

**Alternative.** Retain concurrent fetches with explicit handling of transient ref contention.

**Refactoring risk.** A global lock around every Git command would reduce slot throughput.

**Resolution (Phase 4.5 S3a).** The factory shares one WorktreeManager across checkout preparation, delivery and release. Strict refresh fetches and verifies one main SHA under the manager lock. Detached worktrees, merge checks and each pass over archive directories use the verified commit. The lock covers host-managed operations on that repository. External Git processes and harnesses can still move shared refs.

### A18. Review write failures have inconsistent effects

**Medium · Risk · M**

**Evidence** · [review_loop.go:175–215](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L175-L215) · [review_loop.go:327–350](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L327-L350) · [conflict.go:392–410](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict.go#L392-L410)

**Scenario and cause.** A failed round comment sets writeFailed. Approval can still lead to Ready, while a later round-limit handoff takes that flag into account. Several conflict escalation callers discard the delivery result. Future recovery may depend on trustworthy public history.

**Recommendation.** Keep attribution and diagnostics best-effort. Treat Ready as required. Track escalation comment and label delivery separately. Characterize current approval behavior and clarify the OpenSpec contract before making the comment mandatory.

**Alternative.** Permit Ready with a warning and retain local proof of review.

**Refactoring risk.** Changing the comment policy can change exit codes and user-visible outcomes.

### A19. A final telemetry update can be lost

**High · Risk at d01b897 · M**

**Evidence** · [writer.go:288–325](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L288-L325) · [writer.go:379–450](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L379-L450) · [writer.go:552–594](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L552-L594) · [writer_test.go:344–389](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer_test.go#L344-L389)

**Scenario and cause.** Writer.Update intentionally returns false when its bounded queue is full. A later complete summary can recover intermediate state. A terminal update may have no successor. A merged run can remain running and become interrupted on restart. The overload test explicitly retries the last update until accepted.

```go
select {
case w.ch <- update{sum: r, ev: ev}:
    return true
default:
    w.dropped.Add(1)
    return false
}
```

**Recommendation.** Separate coalesced progress, ordinary updates and completion. Reserve bounded capacity or retain the latest terminal state per active run. Report loss without blocking a worker indefinitely or changing a PR outcome.

```go
func (w *Writer) Progress(id string, note string, turn int)

func (w *Writer) Update(summary RunSummary, event *Event) bool

func (w *Writer) Finish(summary RunSummary) bool
```

**Alternative.** Retry final admission for a bounded time and diagnose failure.

**Refactoring risk.** Preserve bounded memory and nonblocking telemetry under slow storage.

### A20. Provider pause integration is incomplete

**High · Pending at d01b897 · L**

**Evidence** · [quota_pause.go:142–165](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/quota_pause.go#L142-L165) · [quota_pause.go:317–429](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/quota_pause.go#L317-L429) · [pause.go:287–384](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/runner/pause.go#L287-L384) · [harness-rate-limit-pause/tasks.md](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/openspec/changes/harness-rate-limit-pause/tasks.md)

**Scenario and cause.** Verified quota failures, shared pauses, a single recovery probe, dispatch suspension, retained implementation worktrees, issue and claim revalidation and single-batch handling are present. Other roles can skip calls with an error at this snapshot. Q2.2–Q2.4 cover role-specific continuation.

**Recommendation.** Share permit acquisition, waiting, cancellation, probe handling and call accounting. Let each workflow revalidate its own facts. Implementation checks the issue, review checks Draft and SHA, repair checks the branch and partial merge, and archive checks eligibility and existing PRs.

**Alternative.** Implement the role loops first and extract duplication after Q2.4 if the common part is small.

**Refactoring risk.** A universal retry wrapper can replay completed writes.

### A21. Pass-local state lives on the lifecycle manager

**Medium · Improvement · S**

**Evidence** · [lifecycle.go:61–76](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L61-L76) · [lifecycle.go:102–122](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L102-L122) · [lifecycle.go:529–534](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L529-L534)

**Scenario and cause.** passFailed is reset at entry and changed by nested operations whose boolean returns only describe changes. This hides part of the result, complicating cancellation and reuse.

```go
m.passFailed = false
changed := m.reconcile(ctx)
return idleResult{
    changed: changed,
    failed:  m.passFailed && ctx.Err() == nil,
}
```

**Recommendation.** Return a composable pass result. Keep cooldowns on the long-lived manager.

```go
type PassResult struct {
    Changed bool
    Failed  bool
}

func (r PassResult) Combine(other PassResult) PassResult {
    return PassResult{
        Changed: r.Changed || other.Changed,
        Failed:  r.Failed || other.Failed,
    }
}
```

**Alternative.** Use an object scoped to the current pass for accumulating errors.

**Refactoring risk.** Preserve partial success and independent failures.

### A22. Telemetry publication cost grows with run history

**Low · Risk at d01b897 · M**

**Evidence** · [writer.go:611–667](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L611-L667) · [recover.go:30–65](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/recover.go#L30-L65) · [aggregate.go:149–208](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/aggregate.go#L149-L208)

**Scenario and cause.** The writer retains runs, scans them to publish snapshots, sorts completed runs before trimming recent history and recomputes dirty aggregates. Recovery loads summaries. With tens of thousands of runs this may increase latency and dropped updates.

**Recommendation.** Benchmark representative histories before introducing incremental aggregates and a bounded recent set.

**Alternative.** Rotate history while retaining aggregates.

**Refactoring risk.** Premature optimization complicates recovery and can double-count usage.

### 4.3 Implementation, documentation and OpenSpec

| Contract | Observed behavior | Assessment |
|---|---|---|
| One local owner | Absent in 0.0.5, present at d01b897 | Planned rollout |
| Last line of --once | Cleanup logs follow the summary | A09 |
| Complete GitHub relationships | Some missing fields look empty | A03 |
| Preserve completed OpenSpec tasks | Missing lines can pass validation | A02 |
| Shared repair budget | May reset on ownership transfer | A06 |
| Comment on each review | Comment failure can still permit Ready | A18, clarify policy |
| Foreign sub-issues | All-closed foreign children alone do not satisfy the local child guard | Clarify expected behavior |
| Reuse archive PR | Identity and eligibility need additional checks | A11 |
| Codex stdout fallback | The later snapshot accepts the output file only | Active contract change |
| Claude and agy JSON | Later adapters use streaming JSON | Active migration |
| Writer and heartbeat | Implemented components awaiting CLI integration | D4.1 |
| Dashboard | Package exists, --ui wiring pending | D4.2 |
| Quota resume for every role | Only implementation fully integrated at d01b897 | Q2.2–Q2.4 |
| Release eligibility | Lifecycle checks a release/ prefix, release CI also checks the version | Different contracts |

A milestone can pass the factory prefix check and fail the release workflow's tag format check. Putting version validation in the factory requires an explicit release policy decision.

**Evidence** · [README](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/README.md#L5) · [README:43–48](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/README.md#L43-L48) · [issue-claim-tracking:66–75](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/issue-claim-tracking/spec.md#L66-L75) · [architecture:265](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/docs/architecture.md#L265) · [architecture:265](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/docs/architecture.md#L265) · [automated-pr-review:39–51](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/automated-pr-review/spec.md#L39-L51) · [feature-auto-close:21–44](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/feature-auto-close/spec.md#L21-L44) · [milestone-auto-release:32–49](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/milestone-auto-release/spec.md#L32-L49) · [multi-harness-coder:19–22](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/openspec/specs/multi-harness-coder/spec.md#L19-L22) · [release.yml:28–57](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/.github/workflows/release.yml#L28-L57)

## 5. Design pattern recommendations

### 5.1 Decisions

| Area | Problem | Pattern | Alternative | Benefit | Cost | Verdict |
|---|---|---|---|---|---|---|
| Issue delivery | Many duties in run | Explicit orchestrator | Related functions | Visible order | Low | Adopt |
| Review | Loops and rechecks | Local state machine | Loop and switch | Testable transitions | Low | Adopt |
| Conflicts | Budget across checks | Policy and state | Existing repairer | Shared rules | Low | Adopt |
| Release | External changes | Reconciliation | Merge events | Recovery | Existing | Keep |
| Cleanup | Every exit path | Scoped ownership | Finalizer chain | Reliability | Minimal | Keep |
| PR completion | Distinct triggers | Chain of Responsibility | Explicit calls | Little | High | Reject |
| Data preparation | Repeated transforms | Pipeline | Functions | Clear stages | Low | Use locally |
| Selection | Ordering embedded in GitHub | Strategy or policy | Function argument | Local ordering | Low | Extract rules |
| Providers | Different CLI contracts | Adapter | Provider switch | Isolated integration | Existing | Strengthen |
| Agent setup | Repeated wiring | Factory function | Shared constructor | Less duplication | Low | Adopt |
| Quota | Shared admission rules | Decorator | Function wrapper | One gate | Medium | Use locally |
| Eligibility | Rules mixed with calls | Policy | Pure functions | Table tests | Low | Adopt |
| GitHub | Global commands | Consumer ports | Function fields | Test isolation | Low | Gradual |
| Checkpoints | Durable resume | Narrow repository | Concrete file store | Isolated storage | Medium | Defer until resume |
| GitHub issues | External source | Generic repository | GitHub client | Little | Medium | Reject |
| Telemetry | Multiple views | Observer and snapshots | Callback | Independent UI | Low | Keep |
| Business workflow | Required ordering | Publish/subscribe | Direct calls | Little | High | Reject |
| External changes | Partial completion | Saga principles | Reconciliation | Safe continuation | Medium | Selective |
| Blueprint steps | Configurable operations | Command | Functions | Extensibility | Medium | Defer |
| Domain rules | I/O coupling | Functional core, imperative shell | Procedural services | Predictable tests | Low | Adopt |
| All workflows | Possible future growth | Generic graph engine | Built-in workflows | Limited today | Very high | Defer |

### 5.2 Why a chain is a poor fit for PR completion

A handler can handle a request, pass it on or stop. Consider this attractive but misleading API.

```go
type Handler interface {
    Handle(ctx context.Context, result Result) error
}
```

```go
handlers := []Handler{
    UpdateIssue{},
    CleanupWorktree{},
    ReleaseSlot{},
    CheckFeatures{},
    CheckMilestones{},
    ArchiveOpenSpec{},
}
```

These handlers have no common trigger. Cleanup is required after coder failure. Issue closure depends on GitHub. Feature checks require idle capacity and archiving requires an eligible milestone. A failed issue update must never prevent cleanup. The coordinator must receive a result even if cleanup fails. One failed Feature need not block an unrelated milestone.

Ownership also differs. Workers cannot mutate the scheduler's active map. The scheduler has no reason to construct archive prompts. A release reconciler does not own completed Issue worktrees. A saved index in the chain would still require revalidating external state after a crash.

Ordered skill lookup is a genuine first-match problem. Try an explicit path, project skills, legacy agent skills and finally embedded defaults, as proposed in repo-init-and-embedded-skills. A loop handles this without handler classes.

```go
for _, source := range sources {
    skill, found, err := source.Lookup(name)
    if err != nil {
        return nil, err
    }
    if found {
        return skill, nil
    }
}
```

### 5.3 Pipelines

A pipeline fits data transformations in the harness.

```text
stdout
 → stream decoder
 → envelope validation
 → structured payload
 → result validation
 → typed result
```

The selection process also has ordered filters.

```text
Issue snapshot
 → exclude parents
 → check labels
 → check claims
 → check blockers
 → rank
```

Keep network calls explicit and lazy. Avoid reflection, generic middleware or fetching an entire dependency graph just to fill two slots.

### 5.4 Local state machines

Review, conflict recovery, quota pauses and future PR resume each have a small set of transitions. One global machine would multiply independent dimensions.

```text
Issue state × PR state × Review state ×
Conflict state × Quota state × Slot state
```

Extract the verdict decision currently embedded in the review loop.

**Evidence** · [review_loop.go:184–221](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop.go#L184-L221)

```go
type ReviewAction uint8

const (
    ReviewInvalid ReviewAction = iota
    VerifyApproval
    ApplyFix
    HandOff
)

func DecideReview(
    verdict Verdict,
    round, limit int,
) ReviewAction {
    switch {
    case round < 1 || round > limit:
        return ReviewInvalid
    case verdict == Approve:
        return VerifyApproval
    case verdict != RequestChanges:
        return ReviewInvalid
    case round == limit:
        return HandOff
    default:
        return ApplyFix
    }
}
```

VerifyApproval still requires fresh host checks. A new decision needs an action, a rule, table cases and a corresponding orchestrator branch. A state machine library adds little here.

### 5.5 Saga principles and compensation

| Completed action | Safe response |
|---|---|
| Acquired worktree, slot or PR registration | Release it |
| Created temporary schema | Remove it |
| Posted review comment | Usually retain it |
| Pushed a commit | Avoid automatic rollback |
| Created a PR | Leave it open unless a specific policy authorizes closure |
| Merged a PR | No automatic rollback |
| Closed a milestone | No automatic reopening |

Compensate local allocations, confirm external postconditions, make writes repeatable where possible and hand off ambiguous situations. A generic undo log could erase useful human work.

### 5.6 Events and observers

Useful notifications include stage changes, terminal outcomes and provider availability.

```go
type StageChanged struct {
    RunID string
    Stage Stage
    At    time.Time
}
```

```go
type AttemptFinished struct {
    RunID   string
    Outcome Outcome
    At      time.Time
}
```

```go
type ProviderPaused struct {
    Provider string
    RetryAt  time.Time
}
```

A callback or small observer can feed telemetry, local diagnostics, dashboard projections and future metrics. Avoid using an event bus to drive required work.

```go
bus.Publish(PRMerged{})
```

Independent subscribers such as the following would obscure ordering and the completion boundary of a single batch.

```text
CleanupWorktree
ReleaseSlot
CloseFeature
CloseMilestone
```

## 6. Target architecture

### 6.1 Approach

| Approach | Fit | Recommendation |
|---|---|---|
| Layered architecture | Moderate | Separate concerns logically without mandatory layers |
| Clean architecture | Partial | Adopt dependency direction and isolated decisions |
| Hexagonal architecture | Strong at integration boundaries | Use small ports for Git, GitHub, agents and persistence |
| Vertical slices | Strong | Organize application behavior by Issue, PR and Release |
| Modular monolith | Very strong | Keep one module, process and executable |
| Package by feature | Strong | Group policies with the scenarios that use them |
| Targeted changes in place | Strong initially | Extract only after tests protect the boundaries |

Use a modular monolith with application packages, a small functional core and explicit adapters.

### 6.2 Proposed layout

```text
dumb-factory/
├── main.go
├── cli.go
├── wiring.go
├── shutdown.go
│
├── internal/
│   ├── factory/
│   │   ├── scheduler.go
│   │   ├── selection.go
│   │   ├── dispatch.go
│   │   ├── results.go
│   │   ├── idle.go
│   │   └── *_test.go
│   │
│   ├── delivery/
│   │   ├── issue.go
│   │   ├── publication.go
│   │   ├── review.go
│   │   ├── review_policy.go
│   │   ├── monitor.go
│   │   ├── conflict.go
│   │   ├── recovery.go
│   │   ├── registry.go
│   │   ├── outcome.go
│   │   ├── prompts.go
│   │   └── *_test.go
│   │
│   ├── release/
│   │   ├── reconcile.go
│   │   ├── feature.go
│   │   ├── milestone.go
│   │   ├── archive.go
│   │   ├── policy.go
│   │   └── *_test.go
│   │
│   ├── runner/
│   │   ├── coder.go
│   │   ├── reviewer.go
│   │   ├── harness.go
│   │   ├── providers.go
│   │   ├── transcript.go
│   │   ├── stream.go
│   │   ├── quota.go
│   │   ├── pause.go
│   │   └── *_test.go
│   │
│   ├── git/
│   │   ├── repository.go
│   │   ├── worktree.go
│   │   ├── checkout.go
│   │   ├── merge.go
│   │   ├── resolution.go
│   │   └── *_test.go
│   │
│   ├── github/
│   │   ├── client.go
│   │   ├── issues.go
│   │   ├── claims.go
│   │   ├── pulls.go
│   │   ├── milestones.go
│   │   ├── labels.go
│   │   ├── pagination.go
│   │   └── *_test.go
│   │
│   ├── hostcmd/
│   │   └── hostcmd.go
│   │
│   ├── config/
│   │   ├── config.go
│   │   ├── agent.go
│   │   └── setup.go
│   │
│   ├── store/
│   │   ├── lock.go
│   │   ├── state.go
│   │   ├── model.go
│   │   ├── writer.go
│   │   ├── recover.go
│   │   ├── aggregate.go
│   │   └── ...
│   │
│   └── dashboard/
│       ├── dashboard.go
│       ├── server.go
│       ├── static.go
│       └── template.html
│
├── docs/
├── openspec/
├── .agents/
└── go.mod
```

This is a destination, not a requirement to create every file at once. Store and dashboard follow the existing 0.0.6 work. Keep main.go at the root and preserve go build . for the single executable. Separate generic layers for entities, services, repositories and use cases would make navigation harder at this scale. Avoid miscellaneous utility packages.

### 6.3 Dependency direction

```mermaid
flowchart TD
    Main["main<br/>CLI and composition root"]

    Factory["internal/factory<br/>Scheduling and batches"]
    Delivery["internal/delivery<br/>Issue and PR workflows"]
    Release["internal/release<br/>Features and milestones"]

    Config["internal/config"]
    Git["internal/git"]
    GH["internal/github"]
    Runner["internal/runner"]
    Host["internal/hostcmd"]
    Store["internal/store"]
    Dashboard["internal/dashboard"]

    Main --> Config
    Main --> Factory
    Main --> Delivery
    Main --> Release
    Main --> Runner
    Main --> Store
    Main --> Dashboard

    Factory -->|Run work| Delivery
    Factory -->|Idle callback| Release
    Factory --> GH

    Release -->|Publish and monitor PR| Delivery
    Release --> GH
    Release --> Git
    Release --> Runner

    Delivery --> Git
    Delivery --> GH
    Delivery --> Runner

    Git --> Host
    GH --> Host
    Runner --> Host

    Dashboard --> Store

    Delivery -. Callback events .-> Store
    Factory -. Callback events .-> Store
    Release -. Callback events .-> Store
```

Dotted edges represent data flow. Main can adapt callbacks without exposing storage types to every workflow. The existing idle callback can also avoid a direct dependency from factory to release.

Delivery has no knowledge of the scheduler or release eligibility. Release reuses PR operations. Runner needs only invocation context and identifiers. Git has no review-round rules. GitHub gathers external facts. The scheduler chooses work, the workflow decides what runs next, storage records observations and the dashboard reads them.

### 6.4 Package responsibilities and migration

| Package | Main API | Move or keep | Dependencies and rationale |
|---|---|---|---|
| main | run, parseFlags, wire, shutdown | CLI and construction | Compose all packages at one entry point |
| factory | Scheduler, Assignment, BatchReport, Select | pool, dispatch, cooldowns, combineIdle | GitHub reads and work/idle callbacks, owns concurrency invariants |
| delivery | IssueWorkflow, PullWorkflow, ReviewState, RepairBudget, Result | worker, review, monitor, conflict, published repair | Git, GitHub and runner share PR invariants through this workflow |
| release | Reconciler, FeatureDecision, MilestoneDecision, Archiver | lifecycleManager and archiveRunner | Delivery and relevant adapters, independent idle policy |
| runner | Coder, Reviewer, Invocation, PauseCoordinator | AI adapters and transport | Host command facilities and standard library, isolates CLI differences |
| git | Repository, WorktreeManager, Checkout, MergeCheck | Local identity, merge checks and push | hostcmd, owns shared refs and checkout safety |
| github | Client, Issue, PullRequest, MilestoneInfo | Remote publishing, snapshot and labels | hostcmd, owns API details and pagination |
| hostcmd | Run, Git, GH, CleanupContext | Retain | Standard library, uniform deadlines |
| config | Config, AgentConfig, Load, Validate | Configuration and setup | Standard library, preserve compatibility |
| store | Store, Writer, Snapshot, Recovery, RepoLock | Keep 0.0.6 implementation | Standard library, one local state owner |
| dashboard | Server, Static, Render | Keep 0.0.6 implementation | Store snapshots and standard library, independent presentation |

Using github.Issue in application code is reasonable while GitHub is the only supported source. Introduce independent data types when the domain meaning diverges from the transport or another source actually exists.

### 6.5 Composition root

Construction currently spans run, issueWorker.newReviewLoop, newPublishedRepair, newLifecycleManager and archiveRunner.newCoder. A single composition root can show the application structure without a dependency injection container.

```go
func buildFactory(
    cfg config.Config,
    repo *git.Repository,
    gh *github.Client,
    agents *runner.Agents,
    logger *slog.Logger,
) *factory.Scheduler {
    deliveryService := delivery.New(delivery.Options{
        Git:    repo,
        GitHub: gh,
        Agents: agents,
        Logger: logger,
    })

    releases := release.New(release.Options{
        Git:      repo,
        GitHub:   gh,
        Delivery: deliveryService,
        Logger:   logger,
    })

    return factory.New(factory.Options{
        Slots:    cfg.EffectiveSlots(),
        Work:     deliveryService.RunIssue,
        Discover: gh.ListOpenIssues,
        Idle: factory.CombineIdle(
            deliveryService.ReconcileConflicts,
            releases.Reconcile,
        ),
        Logger: logger,
    })
}
```

These signatures illustrate the intended direction. Extract actual dependencies before settling the public API.

### 6.6 Consumer-owned interfaces

The lifecycle dependency struct has about a dozen function fields. Function injection works well until a single dependency bag spans several scenarios.

**Evidence** · [lifecycle.go:27–54](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L27-L54)

Avoid forcing consumers to implement an entire service.

```go
type GitHub interface {
    // Dozens of methods.
}
```

A Feature consumer can instead declare only what it reads and writes.

```go
type FeatureSource interface {
    ListIssues(context.Context) ([]github.Issue, error)

    SubIssues(
        context.Context,
        int,
    ) ([]github.RelatedIssue, error)
}
```

```go
type FeatureCloser interface {
    CloseIssue(context.Context, int, string) error
}
```

For a single replaceable operation a function is sufficient.

```go
type CloseIssueFunc func(
    context.Context,
    int,
    string,
) error
```

Introduce an interface when the caller really needs to substitute behavior independently.

## 7. Workflow redesign

### 7.1 Independent lifetimes

| Lifetime | Owner | Starts | Ends |
|---|---|---|---|
| Operation | Adapter | Git, GitHub or agent invocation | Result, timeout or cancellation |
| Issue attempt | Delivery | Assignment | Merge, failure, handoff, escalation or cancellation |
| Slot | Scheduler | Reservation | Result received |
| PR | GitHub and PR workflow | Publication | Merge or closure |
| Feature | Release reconciler | Observed open Feature | Confirmed closure |
| Milestone | Release reconciler | Observed release milestone | Confirmed closure |
| Factory | Composition root | Ownership acquisition | Cleanup and lock release |

PRs can outlive workers and processes after handoff, escalation, cancellation, interrupted review or archive publication. Model the attempt separately from the external PR.

### 7.2 Issue orchestration

Show the required order in one procedure and delegate external details.

```go
func (w *IssueWorkflow) Run(
    ctx context.Context,
    issue github.Issue,
) Result {
    prompt, err := w.buildPrompt(issue)
    if err != nil {
        return failed(StagePrepare, err)
    }

    dir, cleanup, err := w.prepare(ctx, issue.Number)
    if err != nil {
        return failed(StagePrepare, err)
    }
    defer cleanup()

    change, err := w.implement(ctx, issue, dir, prompt)
    if err != nil {
        return classify(StageCoding, err)
    }

    pr, err := w.publish(ctx, issue, dir, change)
    if err != nil {
        return classify(StagePublishing, err)
    }

    return w.pulls.Process(ctx, pr, dir)
}
```

If preparation fails partway through, prepare must release any partial allocation itself. Successful acquisition transfers that obligation to the caller. Each step can now be tested independently. A quota wait belongs to the interrupted operation. PR processing can be reused without duplicating setup.

### 7.3 PR state and automation phase

Model externally visible state separately from the current automation phase.

```go
type PRState uint8

const (
    PRUnknown PRState = iota
    PROpen
    PRMerged
    PRClosed
)
```

```go
type Phase uint8

const (
    PhaseUnknown Phase = iota
    Reviewing
    Fixing
    CheckingMergeability
    Repairing
    WaitingForMerge
    AwaitingHuman
    Finished
)
```

Keep Draft status, head, labels and mergeability on the snapshot. An open Draft awaiting a human is a valid combination.

| Current phase | Event | Action | Next phase |
|---|---|---|---|
| Publishing | PR without reviewer | Start watching | WaitingForMerge |
| Publishing | Draft created | Verify SHA | Reviewing |
| Reviewing | Approval | Recheck head and base | CheckingMergeability |
| Reviewing | Changes requested | Check budget | Fixing |
| Reviewing | Budget spent | Record handoff | AwaitingHuman |
| Fixing | Fix pushed | Confirm new SHA | Reviewing |
| CheckingMergeability | Clean and approved | Mark Ready | WaitingForMerge |
| CheckingMergeability | Confirmed conflict | Repair | Repairing |
| WaitingForMerge | Conflict | Confirm ownership | Repairing |
| Repairing | New SHA with review | Review new head | Reviewing |
| Repairing | New SHA without review | Continue watching | WaitingForMerge |
| Any active step | Provider quota | Retain pending operation | Same logical phase |
| Any active step | Unsafe external change | Stop automated writes | AwaitingHuman |
| Monitoring | Merged | Record success | Finished |
| Monitoring | Closed | Record closure without merge | Finished |
| Any active step | Cancellation | Stop work and release resources | Attempt finished |

Provider availability is an independent dimension. Keep the pending step and its budget instead of creating a phase for each possible paused combination.

### 7.4 Separate observation from decision

mergeMonitor.run currently reads a snapshot, classifies errors, calculates backoff, selects an action, invokes repair, logs and waits. Extract the decision.

```go
type MonitorAction uint8

const (
    MonitorRetry MonitorAction = iota
    MonitorWait
    MonitorRepair
    MonitorHandOff
    MonitorMerged
    MonitorClosed
)

func DecideMonitor(
    snapshot PRSnapshot,
    ownership Ownership,
) MonitorAction {
    switch {
    case snapshot.IsMerged():
        return MonitorMerged
    case snapshot.IsClosed():
        return MonitorClosed
    case !snapshot.MergeableKnown():
        return MonitorRetry
    case !snapshot.Conflicting():
        return MonitorWait
    case snapshot.HumanHold:
        return MonitorWait
    case !ownership.Matches(snapshot):
        return MonitorHandOff
    default:
        return MonitorRepair
    }
}
```

The monitor retains I/O and timing.

```go
snapshot, err := m.read(ctx, pr)

if err != nil {
    return m.retry(ctx, err)
}

switch DecideMonitor(snapshot, ownership) {
case MonitorMerged:
    return merged()
case MonitorClosed:
    return closed()
case MonitorRepair:
    return m.repair(ctx, snapshot)
}
```

Table tests can exercise terminal states, unknown mergeability, human holds, ownership changes and conflicts without running Git or sleeping.

### 7.5 Completion model

```mermaid
flowchart TD
    Outcome["Observation received"]
    Classify["Classify outcome"]
    Merged{"Merge confirmed?"}
    Mandatory["Required post-merge work"]
    Result["Build attempt result"]
    Registry["Release PR registration"]
    Workspace["Attempt worktree cleanup"]
    Done["Send workerDone"]
    Slot["Free slot"]
    Report["Update batch report and cooldown"]
    Optional["Optional telemetry"]
    Schedule["Next scheduling decision"]
    Idle{"Idle conditions met?"}
    Reconcile["Conflict and release reconciliation"]

    Outcome --> Classify --> Merged
    Merged -->|Yes| Mandatory --> Result
    Merged -->|No| Result
    Result --> Registry --> Workspace --> Done --> Slot
    Slot --> Report --> Schedule
    Report -.-> Optional
    Schedule --> Idle
    Idle -->|Yes| Reconcile
    Idle -->|No| Schedule
```

There is little dedicated post-merge work today. Introduce a concrete function when the first required action appears. Avoid a speculative list of empty handlers.

### 7.6 Adding a mandatory post-merge step

The worker currently maps monitor results directly to worker results.

```go
switch outcome {
case monitorMerged:
    return workMerged
case monitorHandoff:
    return workHandoff
case monitorEscalated:
    return workEscalated
}

return workFailed
```

Suppose a new requirement calls for confirming an integration after merge. Place it only on the confirmed merge path.

```go
func (p *PullWorkflow) finish(
    ctx context.Context,
    pr PRRef,
    observed Observation,
) Result {
    switch observed.State {
    case PRMerged:
        return p.afterMerge(ctx, pr)
    case PRClosed:
        return closedWithoutMerge(pr)
    default:
        return unexpectedState(pr)
    }
}
```

```go
func (p *PullWorkflow) afterMerge(
    ctx context.Context,
    pr PRRef,
) Result {
    if err := p.confirmIntegration(ctx, pr); err != nil {
        return Result{
            PR:      pr,
            State:   PRMerged,
            Outcome: Failed,
            Err:     err,
        }
    }

    return Result{
        PR:      pr,
        State:   PRMerged,
        Outcome: Merged,
    }
}
```

Preserve both facts when confirmation fails. The PR merged and the required follow-up failed. Reimplementing the already integrated issue would be unsafe. A follow-up that must survive restart also requires a checkpoint or reconciliation against an observable postcondition.

### 7.7 Adding optional worker completion behavior

For example, record extra statistics after the scheduler releases capacity and updates its report.

```go
func (s *Scheduler) finish(done WorkerDone) {
    s.release(done.Slot, done.Issue)
    s.report.Record(done.Result)
    s.applyCooldown(done)

    if s.onFinished != nil {
        s.onFinished(done)
    }
}
```

The observer receives facts, cannot change the outcome or own a slot, and must return promptly. The bounded writer suits that contract. A slow network operation requires explicit scheduling, lifetime and retry decisions.

### 7.8 Resource cleanup

Use scoped ownership for the workspace and PR registration.

```go
dir, release, err := workspaces.Acquire(ctx, issue)
if err != nil {
    return failed(StagePrepare, err)
}

defer func() {
    if err := release(); err != nil {
        logger.Warn("workspace cleanup failed", "err", err)
    }
}()
```

```go
if !registry.Acquire(pr) {
    return alreadyOwned(pr)
}

defer registry.Release(pr)
```

LIFO order releases the registration before the workspace, returns the result and then lets the worker send it to the coordinator. Keep cleanup diagnostics separate from the PR result.

**Evidence** · [main.go:669–776](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L669-L776)

A defer guarantees an attempt on normal return. Removal can still fail, and SIGKILL or power loss can bypass all defers. Keep the independent cleanup deadline, filesystem fallback and metadata pruning. Child processes of a harness require separate consideration.

### 7.9 Error and retry policy

| Operation | Condition | Response |
|---|---|---|
| Claim discovery | Incomplete listing | Suppress dispatch |
| Blockers | Unknown | Defer this issue |
| Worktree preparation | Git failure | Clean partial resources and fail |
| Coder | Invalid output | Stop attempt |
| Agent | Verified quota | Pause the pending step in continuous mode |
| Merge check | Technical error | Bounded retries |
| Merge check | Confirmed conflict | Separate repair budget |
| Push | Unknown result | Verify remote head |
| PR creation | Unknown result | Find a matching PR |
| Review | Changed SHA | Withhold promotion |
| Ready | Unknown result | Check Draft state and SHA |
| PR monitoring | Temporary outage | Backoff |
| Feature | Incomplete children | Keep open |
| Milestone | Eligibility changed | Reconcile later |
| Archive | Operational failure | Milestone cooldown |
| Telemetry | Disk error | Warn and continue |
| Shutdown | Context canceled | Drain workers and clean up independently |

Retry the smallest safe operation with known preconditions. Repeating implementation, publication and review as a unit can duplicate external effects.

### 7.10 Restart behavior

| At interruption | What the reviewed code can recover |
|---|---|
| Unstarted issue | Normal discovery |
| Coder active, no PR | Issue may be assigned again |
| Unpublished commits | Local branch may remain, continuation is not guaranteed |
| Pushed branch without PR | An open claim may be absent |
| Draft PR | Claim persists, review does not automatically resume |
| Ready PR | Idle conflict reconciliation may revisit it |
| Merged PR | GitHub and release reconciliation determine subsequent state |
| Closed unmerged PR | Issue may become eligible again |
| Open archive PR | Reuse if eligibility and lookup succeed |
| Changes already archived | Verified absence permits closure |
| Hard kill | Runtime directory may remain |
| Unfinished telemetry record | Store.Recover can mark it interrupted at d01b897 |

The following target incorporates explicit authorization for the proposed resume flow.

```mermaid
flowchart TD
    Start["Startup"]
    Lock["Acquire repository lock"]
    Verify["Verify checkout and repository"]
    Recover["Recover telemetry history"]
    Observe["Read GitHub and Git"]
    Check["Inspect pending checkpoints"]
    Safe{"Safe to continue?"}
    Resume["Continue authorized step"]
    Human["Keep claim and notify operator"]
    Normal["Normal scheduler"]

    Start --> Lock --> Verify --> Recover --> Observe
    Observe --> Check --> Safe
    Safe -->|Yes with explicit authorization| Resume
    Safe -->|No| Human
    Resume --> Normal
    Human --> Normal
```

Do not automatically run every discovered Draft. A standalone targeted resume must finish without starting unrelated scheduling or release work. The normal scheduler path applies to an ordinary factory startup.

## 8. State, persistence and observability

### 8.1 State owners

| Category | Examples | Owner and authority | Lifetime | Recovery |
|---|---|---|---|---|
| Domain | Open issue, merged PR, closed milestone | GitHub API | Durable | Reread |
| Git | Commit, branch, ancestry | Local and remote refs | Until refs change | Fetch and verify |
| Scheduling | Active map, slots, cooldowns | Coordinator memory | Process | Rebuild |
| Workflow | Review round, pending step, repairs | Workflow memory or checkpoint | Attempt or PR | Persist selected facts |
| Availability | Deadline, recovery probe | PauseCoordinator | Process | Recreate under current rules |
| Resources | Worktrees, subprocesses, registrations | OS and acquiring scope | Operation | Revalidate and clean up |
| Ownership | Repository lock | OS lock | Process | Reacquire |
| Audit | Decisions and confirmed writes | Verified GitHub and local evidence | Durable | Inspect when required |
| Logs | Diagnostics | Logger and log files | Retention policy | No control dependency |
| Transcripts | Harness output | Runner and transcript file | Retention policy | Diagnostic only |
| Telemetry | Cost, tokens, duration, stages | Writer and run summaries | Durable | Scan summaries |
| Presentation | Dashboard and status API | Immutable snapshots | Derived | Regenerate |

### 8.2 Logs and audit

The scheduler does not parse old transcripts to control execution. Preserve that separation. Ordinary log formatting should be free to change. Public review comments may become recovery evidence. If resume interprets them, version that contract and verify author, PR and SHA. A diagnostic string is insufficient proof of a completed write.

### 8.3 Store assessment at d01b897

The writer uses one goroutine, a bounded queue, coalesced progress, immutable snapshots, atomic publication, separate run summaries and JSONL events, process snapshots and presence-aware metrics. It isolates storage errors and distinguishes unknown cost from a measured zero. Recovery rebuilds totals from summaries without replaying events on top of them.

**Evidence** · [Recover](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/recover.go#L30-L65)

Telemetry permits dropped updates with diagnostics. A permission to repeat a push requires stronger evidence. Give the two consumers distinct contracts if both are needed.

```go
type Telemetry interface {
    Progress(runID string, note string)
    Record(event Event)
}
```

```go
type Checkpoints interface {
    Load(pr PRRef) (Checkpoint, error)
    Save(Checkpoint) error
}
```

Both can use filesystem storage. If checkpoint writes pass through the same writer, provide an acknowledged path that propagates errors. A failed checkpoint must not silently authorize continuation.

### 8.4 Local state layout

```text
<stateDir>/
└── dumb-factory/
    └── <owner>/
        └── <repo>/
            ├── factory.lock
            ├── state.json
            ├── dashboard.html
            ├── runs/
            │   └── <run-id>/
            │       ├── summary.json
            │       └── events.jsonl
            └── checkpoints/
                └── pr-<number>.json
```

This layout is conceptual. Preserve existing file names and add checkpoints only for recovery. Keep disposable worktrees in the separate cache root. The OS lock determines ownership, state.json reports the last observation, summaries supply metrics, events provide diagnostics and a checkpoint records the last safe position. Revalidate external facts with Git and GitHub. A stale heartbeat never grants ownership.

### 8.5 Shutdown

```mermaid
flowchart TD
    Signal["SIGINT / SIGTERM / normal exit"]
    Stop["Stop admission and dispatch"]
    Cancel["Cancel outstanding operations"]
    Drain["Drain worker results"]
    Cleanup["Finish worktree cleanup"]
    UI["Stop HTTP server"]
    Flush["Drain writer and publish stopped state"]
    Lock["Release repository lock"]
    Summary["Print final summary for normal single batch"]
    Exit["Exit"]

    Signal --> Stop
    Stop --> Cancel
    Cancel --> Drain --> Cleanup --> UI --> Flush --> Lock --> Summary --> Exit
```

On normal completion there may be nothing left to cancel. Stop admission, drain outstanding work and coordinate shutdown before releasing repository ownership. A deadline from Writer.Close can mean the writer is still performing I/O. Treat that return differently from confirmation that the goroutine exited. Avoid permitting a second process to write concurrently.

**Evidence** · [Writer.Close](https://github.com/CroixANI/dumb-factory/blob/d01b897ad951f922142f539ac0568591085ffce4/internal/store/writer.go#L379-L399)

## 9. Go-specific review

### 9.1 Concurrency and commands

```go
active := make(map[int]int)
busy := make([]bool, slots+1)
cooldowns := make(map[int]time.Time)
doneCh := make(chan workerDone, slots)
```

Only the coordinator mutates active, busy and cooldowns. Each worker returns one result. A channel with capacity equal to the slot count allows the outstanding batch to finish while discovery runs. The coordinator knows when all workers have returned, so no additional channel close is necessary. Disabling the canceled select arm by assigning nil avoids a busy loop while draining.

**Evidence** · [main.go:349–463](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main.go#L349-L463) · [hostcmd.go:18–35](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/hostcmd/hostcmd.go#L18-L35)

| Operation | Bound |
|---|---|
| Ordinary host command | 2 minutes |
| Git fetch or push | 10 minutes |
| Cleanup | 2 minutes |
| WaitDelay | 5 seconds |
| Coder | 30 minutes |
| Reviewer | 15 minutes |

Keep host command deadlines centralized.

### 9.2 Errors

Current mechanisms include sentinel errors, HeadMismatchError, context cancellation, hostcmd timeouts, escalation strings and several outcome enums. Preserve error chains with %w and errors.Is or errors.As. Make the attempt result carry a stable category separately from diagnostics.

```go
type Result struct {
    Outcome Outcome
    Stage   Stage
    PR      PRRef
    Reason  Reason
    Err     error
}
```

```go
type Reason string

const (
    ReasonHeadChanged Reason = "head_changed"
    ReasonPushFailed  Reason = "push_failed"
    ReasonQuota       Reason = "quota_exhausted"
)
```

```go
func PublicMessage(reason Reason) string
```

Generate public text from a controlled reason. Preserve the existing safeguard against publishing arbitrary subprocess diagnostics.

### 9.3 Context and goroutines

Pass context first. Keep request contexts out of long-lived services and avoid using context as a dependency container. Give cleanup an independent deadline, interrupt retries promptly, check cancellation before new writes and distinguish command timeout from cancellation of an entire scenario.

CommandContext and WaitDelay bound the direct process and pipe wait. A descendant can outlive a harness. Add a fake CLI test with a child holding a pipe before considering platform-specific process groups or Windows Job Objects.

### 9.4 Pure decisions worth extracting

| Function | Facts | Decision |
|---|---|---|
| DecideCandidate | Labels, claims, blockers, cooldown | Select, skip or defer |
| RankCandidates | Eligible candidates | Order |
| ClassifyOutcome | Step outcome and cause | Attempt result |
| DecideReview | Verdict and round budget | Fix, verify or hand off |
| DecideMonitor | Snapshot and ownership | Wait, retry, repair or finish |
| CanRepair | Expected and observed head | Admission |
| FeatureDecision | Child states | Close, keep or unknown |
| MilestoneDecision | State, title, counters | Eligibility |
| ArchiveDecision | References, active changes, PR state | Create, wait, verify or close |
| ClassifyRecovery | Checkpoint and external facts | Continue, stop or hand off |

Keep collection lazy. Pure decisions operate on facts already available at the boundary.

### 9.5 Tests

The current suite covers scheduling, cancellation, batch outcomes, changing milestone data, SHA binding, conflict recovery, actual Git merges and worktrees, pagination and provider wiring.

**Evidence** · [main_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/main_test.go) · [once_exit_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/once_exit_test.go) · [lifecycle_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle_test.go) · [review_loop_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/review_loop_test.go) · [merge_monitor_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/merge_monitor_test.go) · [conflict_git_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/conflict_git_test.go) · [worktree_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/git/worktree_test.go) · [pagination_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/internal/github/pagination_test.go) · [provider_wiring_test.go](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/provider_wiring_test.go)

The most valuable additions exercise interactions between components.

| Proposed test | Contract |
|---|---|
| TestCLIOnceSummaryAfterCleanup | Last line of the whole CLI |
| TestWorkerFailureBeforeCancellation | Earlier failure survives shutdown |
| TestWorkerCleanupBeforeSlotReuse | Resource release order |
| TestWrongCheckoutCannotCloseMilestone | Repository identity |
| TestMissingConnectionIsIncomplete | Strict API completeness |
| TestRepairRejectsUnreadableTasks | Read errors cannot authorize repair |
| TestRepairRejectsDeletedCompletion | Missing completed item |
| TestIdleRepairRejectsChangedOwnership | Revalidate current PR |
| TestArchiveRepairBudgetAcrossPublication | Shared repair limit |
| TestArchiveReuseWithRealisticMilestoneCounters | Realistic API fixture |
| TestAmbiguousPRCreationReconciles | Lost response after PR creation |
| TestTelemetryTerminalUpdateUnderPressure | Saturated writer |
| TestLifecyclePartialFailureThenCancellation | Retain earlier error |
| TestTwoSlotQuotaReviewAndMerge | Independent concurrent workflows |

Go's standard library, fake commands and local Git fixtures suffice.

## 10. Extensibility checks

### 10.1 Nine scenarios

| Change | Today | Proposed design |
|---|---|---|
| New AI provider | Config, harness, coder, reviewer, evidence, stream, quota and wiring | Adapter, normalization and provider fixtures |
| Mandatory post-merge step | Worker, possible monitor mappings and archive path | Explicit afterMerge in the applicable workflow |
| Optional worker completion action | Pool loop, finish and possibly worker | Observer or telemetry projection |
| Additional milestone condition | Initial filter, refresh, reconciliation and GitHub helpers | One policy plus a read for any new fact |
| Different archive mechanism | Lifecycle, archive runner, branch naming and recovery | Specialized archive operation |
| New storage backend | Writer, recovery, state reads and composition | Storage adapter and composition |
| Web dashboard | New in 0.0.5, package present in 0.0.6 | View over immutable snapshots |
| Restart unfinished work | Reconstruct scattered fields from GitHub | Checkpoint, reconciliation and transitions |
| Different issue ordering | GitHub listing, sorting and filters | Scheduler ranking function |

Provider work can still span transport, permissions, streaming, quota and usage parsing. The objective is to confine those differences to runner and avoid new provider branches in scheduling, release or review orchestration.

### 10.2 Changing issue order

```go
type RankFunc func([]Candidate)

func ByIssueNumber(items []Candidate) {
    slices.SortFunc(items, func(a, b Candidate) int {
        return cmp.Compare(a.Number, b.Number)
    })
}
```

```go
rank := s.rank
if rank == nil {
    rank = ByIssueNumber
}

rank(candidates)
```

A future strategy could supply another function.

```go
func ByPriorityThenNumber(items []Candidate)
```

A ranking strategy must preserve eligibility and never override a blocker or claim. Until a second ordering is needed, a plain sort function is sufficient.

### 10.3 Adding a milestone condition

The initial check and the final refresh currently express related rules separately.

**Evidence** · [lifecycle.go:252–258](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L252-L258) · [lifecycle.go:406–435](https://github.com/CroixANI/dumb-factory/blob/94f6b30fba4ed91dcbf0e5f47b45951ea9d19f6b/lifecycle.go#L406-L435)

Share eligibility and keep identity stability explicit.

```go
func EligibleMilestone(m MilestoneFacts) bool {
    return m.Open &&
        strings.HasPrefix(m.Title, "release/") &&
        m.OpenIssues == 0 &&
        m.ClosedIssues > 0
}
```

```go
func StillEligible(
    original, current MilestoneFacts,
) bool {
    return original.Number == current.Number &&
        original.Title == current.Title &&
        EligibleMilestone(current)
}
```

A new requirement can then apply at both decision points without a specification framework. Preserve the existing normalization of titles when building the input facts.

## 11. Refactoring roadmap

Each item is a proposed issue. No issues were filed as part of this review. Keep every intermediate revision runnable. Reconcile this plan with active 0.0.6 tasks before starting work.

### Phase 0 — Characterize existing behavior

#### R01. Protect the end-to-end factory lifecycle

**Effort** M · **Dependencies and related findings** — None

Characterize CLI, pool and idle behavior with fake gh and harnesses before moving logic.

- **Acceptance.** Exit codes, cleanup order, one batch and idle conditions are observable without live GitHub.
- **Tests.** Empty, successful and mixed batches, cancellation, local Git and subprocess helpers.
- **Risk.** Use controlled channels and fake clocks to avoid timing flakes.

#### R02. Capture Git and GitHub boundary behavior

**Effort** M · **Dependencies and related findings** — None

Build fixtures for checkout, API, publishing and repair edge cases.

- **Acceptance.** Record current behavior and pair defect corrections with regression tests.
- **Tests.** Wrong repo, missing GraphQL fields, lost response, object read failure and changed head.
- **Risk.** Simplified mocks may misrepresent GitHub.

### Phase 1 — Quick wins and correctness

#### R03. Verify repository identity at startup

**Effort** M · **Dependencies and related findings** — R02, A01

Remove implicit root fallback and verify remotes before discovery. Retain pre-push checks.

- **Acceptance.** Wrong checkout stops before mutation or worker startup and releases ownership.
- **Tests.** Valid and mismatched fetch/push URLs, missing checkout, cancellation.
- **Risk.** Legacy remote formats.

#### R04. Protect completed OpenSpec tasks

**Effort** M · **Dependencies and related findings** — R02, A02

Separate missing files from Git failures and check deleted completed lines and archive moves.

- **Acceptance.** A read failure or lost completion blocks push. Valid archives still pass.
- **Tests.** Real merge, removed line, failed git show, timeout and moved tasks.
- **Risk.** False positives on legitimate edits.

#### R05. Validate complete GitHub responses

**Effort** M · **Dependencies and related findings** — R02, A03

Validate pageInfo, nodes and required connections. Distinguish null, missing and empty results.

- **Acceptance.** Incomplete claims stop dispatch, uncertain blockers defer one issue and incomplete children prevent closure. Unsupported fallback stays narrow.
- **Tests.** Malformed, null, empty and late-page fixtures.
- **Risk.** Update unrealistic fixtures.

#### R06. Separate cancellation from failure

**Effort** M · **Dependencies and related findings** — R01, A04

Classify canceled work at the worker boundary. Keep cancellation out of cooldown decisions.

- **Acceptance.** Cancellation alone preserves exit 0. Earlier failure preserves exit 1. Drain all slots.
- **Tests.** Controlled send, signal and receive ordering, mixed outcomes, review and repair cancellation.
- **Risk.** Timeout classification.

#### R07. Print the final single-batch report in CLI shutdown

**Effort** S · **Dependencies and related findings** — R01, preferably R06, A09

Return a structured report and print it after cleanup. Coordinate with D4.3.

- **Acceptance.** One final line matches the README and exit code. No false success on cancellation.
- **Tests.** Whole CLI subprocess for successful and failed batches.
- **Risk.** Duplicate reporting or overlapping D4.3 work.

#### R08. Return explicit reconciliation results

**Effort** S · **Dependencies and related findings** — R01, A21

Replace passFailed with a per-pass result. Keep cooldowns on the manager.

- **Acceptance.** One pass cannot contaminate the next. Changed and failed can both be true.
- **Tests.** Existing idle tests, independent failures and cancellation.
- **Risk.** Low if partial results survive.

### Phase 2 — Establish use-case boundaries

#### R09. Extract scheduling policies

**Effort** M · **Dependencies and related findings** — R05

Split discovery from decision and ranking. Retain lazy blocker reads.

- **Acceptance.** Lowest eligible number wins. Skip reasons remain available. No unexplained extra API calls.
- **Tests.** Decision tables and discovery contracts.
- **Risk.** Ordering changes and excess requests.

#### R10. Extract Feature and milestone policies

**Effort** M · **Dependencies and related findings** — R05, R08

Share eligibility and separate reference discovery from archive decisions.

- **Acceptance.** Guard empty Features and unknown children. Recheck after archive with the same policy.
- **Tests.** Foreign children, empty set, rename, new issue and new reference.
- **Risk.** Clarify foreign-only Features.

#### R11. Unify agent settings and construction

**Effort** M · **Dependencies and related findings** — R01

Resolve providers consistently across coder, reviewer, archive and fixes.

- **Acceptance.** Legacy configuration, aliases, read-only review and provider flags remain compatible.
- **Tests.** Provider wiring, Windows executable names, custom binaries and swapped roles.
- **Risk.** Legacy fallback changes.

#### R12. Give PR execution a shared repair budget

**Effort** L · **Dependencies and related findings** — R01, R06

Carry PR identity, expected head and separate logical budgets through publication and monitoring.

- **Acceptance.** Ownership transfer preserves repairs. Each changed SHA is reviewed where required. Technical cancellation does not spend another round.
- **Tests.** Publication repair through monitoring, archive conflict and repeated repair.
- **Risk.** Sensitive transitions warrant small changes.

#### R13. Unify admission for published PR writes

**Effort** M · **Dependencies and related findings** — R03, R12, A05 and A11

Recheck ownership, labels and head. Parse exact archive branches and validate milestone identity.

- **Acceptance.** Unknown facts prevent automated writes. Respect human holds and retain safe recovery paths.
- **Tests.** Label and head changes, forks, wrong base, deleted repository and archive reuse.
- **Risk.** Older PR compatibility.

#### R14. Share Issue and archive publication checks

**Effort** L · **Dependencies and related findings** — R11–R13

Unify verification, conflict gates, supplied PR handling and host publishing with explicit Draft, issue and milestone parameters.

- **Acceptance.** Archive adds no closing keyword or automatic review. Workspace lifetimes remain distinct.
- **Tests.** Issue and archive crossed with supplied and created PRs, clean and conflicting bases.
- **Risk.** Do not erase real differences between scenarios.

### Phase 3 — Extract modules

#### R15. Extract internal/factory

**Effort** M · **Dependencies and related findings** — R06–R09

Move scheduling, dispatch, selection, reports and idle coordination. Keep config and output in main.

- **Acceptance.** Tests can run scheduler without CLI. Channel ownership stays intact. No new goroutines.
- **Tests.** Move pool tests with assertions intact.
- **Risk.** Overly broad exported API.

#### R16. Extract internal/delivery

**Effort** L · **Dependencies and related findings** — R12–R14

Move Issue workflow, publication, review, monitoring, recovery and registration.

- **Acceptance.** No review or repair rules in main. Delivery imports neither factory nor release. Dependencies are explicit.
- **Tests.** Existing review, monitor and conflict suites.
- **Risk.** Move tightly coupled types in successive changes.

#### R17. Extract internal/release

**Effort** M · **Dependencies and related findings** — R10, R14, R16

Move Feature and milestone reconciliation, archive orchestration and cooldowns.

- **Acceptance.** Release leaves slot ownership to scheduler and reuses PR operations. Preserve idle and shutdown semantics.
- **Tests.** Lifecycle suite, archive conflicts and cancellation.
- **Risk.** Import cycles from misplaced shared types.

#### R18. Separate Git, GitHub and agent adapters

**Effort** L · **Dependencies and related findings** — R14, R16

Move local operations to git and remote calls to github. Replace global fakes incrementally and centralize Git refresh.

- **Acceptance.** Runner no longer owns publication policy. Independent clients support parallel tests without cycles.
- **Tests.** Race detector, real Git fixtures and concurrent fake clients.
- **Risk.** Keep mechanical moves separate from behavior changes.

Phase 4.5 S3a completes the Git refresh portion (A17). S3b completes the test isolation portion (A16).

### Phase 4 — Reliability, telemetry and recovery

#### R19. Distinguish terminal telemetry from progress

**Effort** M · **Dependencies and related findings** — 0.0.6 store, A19

Define Finish semantics, bound pending terminal state and verify shutdown ordering.

- **Acceptance.** Progress overload cannot stall workers indefinitely. Stale progress cannot overwrite completion. Diagnose losses without changing Issue results.
- **Tests.** Blocked backend, full queue, canceled shutdown and interrupted recovery.
- **Risk.** Unbounded memory.

#### R20. Complete quota continuation without duplicating orchestration

**Effort** L · **Dependencies and related findings** — R11, preferably R12

Coordinate with Q2.2–Q2.4 for review, fix, archive and conflict recovery. Revalidate each pending step.

- **Acceptance.** Keep rounds and edits, avoid repeated comments and pushes, let other providers work, stop calls on cancellation and never wait in single-batch mode.
- **Tests.** Fake clock, two slots, shared and different providers, human push during pause.
- **Risk.** Retries can amplify orchestration complexity.

#### R21. Wire telemetry and the dashboard at the composition root

**Effort** L · **Dependencies and related findings** — R19, R20

Use D4.1–D4.3 for recovery, startup, progress, quota notifications, static HTML, optional HTTP and shutdown.

- **Acceptance.** One writer outside worktrees. No listener without --ui. Immutable snapshots. UI failure isolated. Release lock after writes stop.
- **Tests.** Full CLI with fake agents, interrupted runs, degraded disk and unavailable port.
- **Risk.** Storage DTOs leaking into application workflows.

#### R22. Reconcile uncertain external writes

**Effort** L · **Dependencies and related findings** — R13, R14

Check postconditions of PR creation, push, Ready, public comments and milestone closure.

- **Acceptance.** Lost responses never cause blind retries. Identity mismatch stops continuation. Confirmed effects are not duplicated.
- **Tests.** Fake transport applies a write and then returns a response error.
- **Risk.** Mistaking another actor's write for our own.

#### R23. Support explicit restart-safe PR resume

**Effort** XL · **Dependencies and related findings** — R12, R13, R19, R22

The [PR review resume specification](../openspec/specs/pr-review-resume/spec.md) defines admission, durable checkpoints, history and GitHub revalidation.

- **Acceptance.** Keep the existing PR. Verify SHA, branch, owner and holds. Resume only safe unconfirmed work. Refuse incomplete history. Distinguish scheduler admission from standalone completion.
- **Tests.** Interrupt before verdict, after push and after approval. Exercise duplicate admission, uncertain writes and external edits. The offline CLI fixture for #116 uses a local Git remote and fake harnesses and `gh`. It verifies admission while the Developer is blocked and foreground recovery after a Ready response is interrupted. Delivery tests exercise interruptions and evidence changes across individual steps.
- **Risk.** Human changes require special protection. Separate from package moves.

### Phase 5 — Defer until there is evidence of demand

| Item | Revisit when | Required evidence |
|---|---|---|
| R24. Nonblocking archive reconciliation | Archive waits delay subsequent releases | Agreed idle and single-batch semantics |
| R25. Incremental telemetry aggregates | History benchmarks show degradation | Measurements at representative scale |
| R26. Persistent slot worktrees | Roadmap 0.0.7 | Stable ownership and cleanup |
| R27. Configurable selection strategies | A second ordering is needed | Concrete priority rules |
| R28. Declarative blueprints | Roadmap 0.1.0 | Stable built-in workflows and step contracts |

### 11.1 Suggested sequence

```mermaid
flowchart TD
    R1["R01–R02<br/>Characterization tests"]

    R2["R03–R05<br/>Git and GitHub correctness"]
    R3["R06–R08<br/>Results and cleanup"]
    R4["R09–R11<br/>Policies and agents"]
    R5["R12–R14<br/>PR workflow"]

    R6["R15–R17<br/>Factory, Delivery, Release"]
    R7["R18<br/>Infrastructure boundaries"]

    R8["R19<br/>Telemetry semantics"]
    R9["R20<br/>Quota integration"]
    R10["R21<br/>Store and dashboard wiring"]
    R11["R22<br/>Uncertain writes"]
    R12["R23<br/>Explicit PR resume"]

    R1 --> R2
    R1 --> R3
    R2 --> R4
    R3 --> R4
    R4 --> R5
    R5 --> R6
    R6 --> R7

    R4 --> R9
    R8 --> R10
    R9 --> R10
    R5 --> R11
    R11 --> R12
    R8 --> R12
```

This is a dependency map, not a release gate. Keep 0.0.6 moving. Address R01–R08 as appropriate, R11 where quota integration needs it, the smallest useful part of R12 and R19–R21 through existing release tasks. Move packages through small independent PRs after stabilizing user contracts.

### 11.2 Definition of done for each change

```bash
gofmt -l .
golangci-lint run ./...
go vet ./...
go test -race ./...
CGO_ENABLED=0 go build ./...
```

Keep production and tests on the Go standard library, retain one binary and all target platforms, preserve human merge authority, and specify any CLI changes first. Avoid new mutable globals. Every acquired resource needs an owner and cancellation behavior. Every external action needs a retry policy. Keep mechanical moves separate from observable behavior changes.

## 12. What should stay as is

### 12.1 One process per repository

The 0.0.6 OS lock meets the local requirement across clones sharing a user state directory. It does not coordinate machines. A distributed scheduler, Redis lock or database is unnecessary.

### 12.2 One coordinator

Keep assignment, cooldown and release state in one goroutine. Additional actor frameworks, broker queues, concurrent maps or independent per-slot schedulers would add ownership questions.

### 12.3 Hold a slot through PR work

Releasing immediately after publication would change limits on in-flight work, GitHub traffic, active worktrees, quotas and conflict recovery. Treat that as a product change requiring an explicit decision.

### 12.4 Host verification

Keep clean checkout, branch, safe refspec, remote identity, PR ownership, SHA, mergeability and resolution checks. The agent proposes changes. Deterministic host code decides whether to publish. Preserve this authority if blueprints arrive.

### 12.5 Release reconciliation

People can close issues manually, edit dependencies, add children, reopen Features, edit milestone descriptions, archive changes elsewhere or merge PRs outside the factory. Periodic observation handles these changes even when no local worker witnessed a merge.

### 12.6 Ordinary Go

Retain context propagation, errors.Is and errors.As, defer, slog, function fields, concrete services, table tests, real Git fixtures and fake clocks. Constructor wiring is sufficient.

### 12.7 Files outside disposable worktrees

Readable JSON summaries and JSONL diagnostics are easy to inspect and back up. They fit a single writer. There is no demonstrated need for a database, migration framework or event sourcing.

### 12.8 Embedded dashboard

The existing dashboard package matches the one-binary requirement. A read-only HTTP API, embedded HTML, CSS and vanilla JavaScript are sufficient without a separate frontend build, WebSocket framework, web server or dashboard process.

**Evidence** · [Dashboard at d01b897](https://github.com/CroixANI/dumb-factory/tree/d01b897ad951f922142f539ac0568591085ffce4/internal/dashboard)

## 13. Refactorings unlikely to pay off now

| Proposal | Cost or drawback |
|---|---|
| Four compulsory Clean Architecture layers | More types and navigation |
| Domain package per noun | Boundaries smaller than real use cases |
| Universal responsibility chain | Hidden ordering and failure semantics |
| Custom workflow engine | A second product to maintain |
| Event sourcing | Difficult replay of external effects |
| CQRS | Immutable snapshots already serve reads |
| Generic GitHub repository abstraction | Hides pagination and relationship semantics |
| Full GitLab abstraction | No second supported backend yet |
| Interface per struct | Larger API without callers needing substitution |
| Provider plugin system | Built-in adapters and constructors suffice |
| Process per slot | Harder resource and ownership management |
| Independent asynchronous lifecycle workers | New concurrency and capacity rules |
| Database now | Additional infrastructure without demonstrated demand |
| Immediate aggregate optimization | No baseline measurements |

## 14. Architectural verdict

The factory already controls concurrency, isolates execution, bounds repair, verifies external state and preserves human merge authority. Reconciliation covers changes made outside the process.

The biggest future cost lies at the intersections. A review can trigger repair, repair can require fresh review, another workflow can recover the same PR, and archive shares only some of these rules. Provider pauses interrupt every role with different revalidation requirements.

Make the state owner, preconditions, observation boundary, completion meaning, retry scope and restart rules visible at each intersection. A universal chain would hide those dependencies.

## 15. Smallest changes with the greatest return

1. **Use one structured attempt result.** Retain the failed stage, external PR state and cause independently. This simplifies reports, scheduling, retry, telemetry and shutdown.

```text
Merged
HandedOff
Escalated
Failed
Canceled
```

2. **Give one PR workflow responsibility for publication, review, monitoring, conflict recovery, ownership and budgets.** Keep ordinary functions and local loops.

3. **Extract five pure decisions first.** They provide high test coverage for a small amount of restructuring.

```go
DecideCandidate(...)
DecideReview(...)
CanRepair(...)
FeatureComplete(...)
MilestoneEligible(...)
```

4. **Keep idle reconciliation independent.** Group Feature, milestone and archive decisions in release. Avoid triggering them from each worker completion.
5. **Separate telemetry and recovery.** Connect the single writer through callbacks and add acknowledged checkpoints for explicit PR resume. Logs, dashboard views and lossy telemetry cannot establish permission to repeat a write.

The target has three application modules — factory, delivery and release — over specialized adapters. Start with A01–A05, explicit results, shared PR ownership and pure decisions. This provides a practical foundation for quota recovery, persistent worktrees and future blueprints while keeping the program straightforward to operate and maintain.
