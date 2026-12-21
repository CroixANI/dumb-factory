# Architecture

`dumb-factory` is a minimal, Go standard-library-only terminal orchestrator that turns a curated GitHub issue queue into pull requests using a headless coding agent.

It intentionally stays thin: it does **not** clone repositories, manage GitHub credentials, run an LLM SDK, or merge pull requests. Instead, it coordinates existing local CLIs (`git`, `gh`, and a headless coder harness: `claude`, `agy` or `codex`) around a well-structured repository. An optional read-only reviewer harness (`claude`, `agy`, or `codex`) can review each Draft PR and drive bounded fix rounds before a human merges.

A bounded pool of worker **slots** (`slots` in config, `--slots` on the command line, default `1`) processes several unblocked issues concurrently. Each active issue runs in its own detached `git worktree` inside a per-process runtime directory, so slots never share a working tree and never touch the repository's primary checkout.

## Architecture principles and enforcement

Use one factory per repository and scale parallel work with slots. The Go standard library covers production and test code. Release builds use `CGO_ENABLED=0`. The factory ships as one executable and delegates Git, GitHub and agent operations to host CLIs.

Since **0.0.6**, the factory enforces one active factory per repository within a shared local user state directory. Separate repositories can run concurrently, each with its own slots, writer and dashboard. Both clones of the same GitHub repository share the same lock. A second invocation for that repository must exit before picking issues or writing shared state. This local lock cannot coordinate separate machines.

A duplicate launch prints the last recorded slot status and exits with code `1`, without contacting GitHub or writing files. Only acquiring the OS lock authorizes a factory to start. See [Repository ownership](./operations.md#repository-ownership) for the lock files and the status report.

Slots send events to one telemetry writer (see [Run history and recovery](./operations.md#run-history-and-recovery)). It owns versioned JSON run summaries, append-only JSONL events and the dashboard snapshot. Each harness keeps its own transcript. Worktree cleanup and slot reuse leave history intact. Readers consume snapshots without competing for writes.

The dashboard uses embedded HTML, CSS and vanilla JavaScript with no external packages or CDN. The writer's snapshot callback regenerates the offline `dashboard.html` at startup and on every transition, never on a heartbeat alone. With `--ui <host:port>` the same snapshots also feed a live server, bound only after the repository lock is held. On shutdown the workers drain, the server stops, the writer drains and publishes its final snapshot, and only then is the lock released. Dashboard failures are warnings and never stop issue work (see [Dashboard](./operations.md#dashboard)). See the [telemetry design](../openspec/changes/archive/2026-12-18-progress-and-cost-dashboard/design.md).

---

## System Overview

```mermaid
flowchart LR
    subgraph Local["Local Environment"]
        CFG["~/.config/dumb-factory/config.json"]
        subgraph DF["dumb-factory (Go binary)"]
            COORD["Coordinator (poll, claims, cooldowns)"]
            POOL["Worker pool: slot 1..N"]
            LIFE["Idle lifecycle reconciler (opt-in)"]
        end
        subgraph RT["Runtime dir (os.UserCacheDir)"]
            WT["worktrees/issue-N (detached at origin/main)"]
            AWT["worktrees/archive-milestone-M (detached at origin/main)"]
        end
        LOGS["log_dir/*.log (per-run transcripts)"]
        REPO["Local Git Repo (AGENTS.md, .agents/skills, openspec/)"]
        CODER["Headless coder harness (claude / agy / codex), one per slot"]
        REVIEWER["Optional read-only Reviewer harness (claude / agy / codex)"]
        GHCLI["gh CLI + git"]
    end

    subgraph GitHub["GitHub Repository"]
        MS["Milestones (release/X.Y.Z)"]
        ISS["Issues (type:feature, type:task, Blocked by)"]
        PR["Pull Requests + CI"]
        REL["GitHub Actions Release Workflow"]
    end

    CFG --> COORD
    COORD -->|"list issues, blockedBy, open-PR claims"| GHCLI
    COORD -->|"dispatch up to free slots"| POOL
    POOL -->|"git fetch origin main + worktree add --detach"| WT
    REPO -->|"shared .git"| WT
    POOL -->|"read workflow_skill"| REPO
    POOL -->|"prompt on stdin (+ Milestone) + JSON schema"| CODER
    CODER <-->|"branch, edit, run checks, commit"| WT
    CODER -->|"structured JSON (+ stderr)"| POOL
    POOL -->|"save stdout/stderr"| LOGS
    POOL -->|"git push + gh pr create [--draft] --milestone (Closes #N) + agent:provider label; poll PR"| GHCLI
    POOL -.->|"review_skill prompt (reviewer enabled)"| REVIEWER
    REVIEWER -.->|"read-only: git diff origin/main...HEAD"| WT
    REVIEWER -.->|"verdict JSON {verdict, summary, comments}"| POOL
    POOL -.->|"round comments, push fixes, gh pr ready / automation-stopped label"| GHCLI
    GHCLI <-->|"REST / GraphQL"| ISS
    GHCLI <-->|"PR state"| PR
    PR -->|"human review & merge"| ISS
    COORD -.->|"all slots idle, nothing workable"| LIFE
    LIFE -.->|"close Feature when all child tasks CLOSED"| ISS
    LIFE -.->|"git ls-tree origin/main openspec/changes/name"| REPO
    LIFE -.->|"PrepareNamed + archive_skill coder"| AWT
    REPO -.->|"shared .git"| AWT
    LIFE -.->|"publish spec/archive-milestone-M PR, wait for merge"| PR
    LIFE -.->|"close completed release/* Milestone"| MS
    MS -->|"milestone closed trigger"| REL
```

Dotted edges are opt-in: the Reviewer edges are active only when `reviewer` is configured (see [Automated PR Review](#automated-pr-review)), and the lifecycle edges only when the lifecycle flags are enabled (see [Feature & Milestone Lifecycle Automation](#feature--milestone-lifecycle-automation)). With the defaults, PRs are opened ready for review and a human closes Features and Milestones manually.

---

## Execution Lifecycle

The coordinator loop owns all scheduling state (active issues, slot occupancy, cooldowns). On each poll tick it fills free slots; each worker keeps its slot occupied from worktree creation until its PR is merged or closed:

```mermaid
sequenceDiagram
    participant DF as Coordinator
    participant W as Worker (slot K)
    participant GH as GitHub (via gh CLI)
    participant WT as Worktree (runtime dir)
    participant Agent as Headless Coder (claude / agy / codex)
    participant Rev as Reviewer harness (optional, read-only)
    participant Human as Human reviewer / CI

    DF->>WT: Create runtime dir, git worktree prune (startup)

    loop Every poll_interval while free slots exist
        DF->>GH: gh pr list --state open (claims via closingIssuesReferences, Closes #N, issue-N branch)
        GH-->>DF: Claimed issue numbers
        DF->>GH: gh issue list (open issues + labels + milestone)
        GH-->>DF: Issues sorted ascending by #
        DF->>DF: Skip type:feature, missing issue_label, active, cooled-down, PR-claimed
        DF->>GH: GraphQL Issue.blockedBy + scan body "Blocked by #NNN"
        DF->>GH: Verify current issue state and number of reopen events
        GH-->>DF: Up to free-slot count of unblocked issues

        alt No workable issue
            opt All slots idle and a lifecycle flag is enabled
                DF->>DF: Idle lifecycle reconciliation (see Feature & Milestone Lifecycle Automation)
            end
            DF->>DF: Re-poll at once if a Feature/Milestone was closed, else wait poll_interval (or exit if --once and nothing active)
        else Workable issue #N found
            DF->>W: Dispatch #N to a free slot (goroutine)
            W->>WT: git fetch origin main + git worktree add --detach worktrees/issue-N origin/main
            W->>Agent: Spawn in worktree (prompt = workflow_skill + issue + **Milestone:** title)
            Note over W,Agent: Heartbeat every 30s; 30m timeout; stderr only to log file when slots > 1
            Agent->>WT: Read AGENTS.md, OpenSpec, code; branch from origin/main; implement; run checks; commit (Co-Authored-By trailer)
            Agent-->>W: JSON {status, prUrl, branch, prTitle, prBody, summary}
            W->>W: Save stdout/stderr transcript to log_dir

            alt status == "success"
                W->>GH: git push + gh pr create [--draft if reviewer] --milestone <title> (Closes #N), unless prUrl given
                W->>GH: Add coder provider, model and effort labels when known
                opt reviewer configured (Draft PR review/fix loop)
                    loop round = 1..max_rounds
                        W->>Rev: review_skill + issue + PR URL + branch + round (stdin)
                        Rev->>WT: Read-only: git diff origin/main...HEAD, AGENTS.md, OpenSpec
                        Rev-->>W: JSON {verdict, summary, comments}
                        W->>GH: gh pr comment (round summary + findings)
                        alt verdict == approve
                            W->>GH: gh pr ready (Draft becomes ready for review)
                        else request_changes and round < max_rounds
                            W->>Agent: workflow prompt + findings, stay on same branch
                            Agent->>WT: Fix, re-run checks, commit
                            Agent-->>W: JSON {status, branch}
                            W->>GH: git push (git.PushBranch)
                        else request_changes on last round, reviewer/fix/push error
                            W->>GH: Escalation comment + label automation-stopped (PR stays Draft)
                            Note over W: Release slot without cooldown (open Draft PR claims #N)
                        end
                    end
                end
                loop Every poll_interval until MERGED or CLOSED (skipped after escalation)
                    W->>GH: gh pr view <prUrl> --json state,mergedAt
                    GH-->>W: OPEN / MERGED / CLOSED
                end
                Human-->>GH: Review & merge PR (auto-closes #N)
            else Failed, timeout, or no PR
                W->>W: Log error/summary
            end
            W->>WT: git worktree remove --force issue-N + prune (always)
            W-->>DF: workerDone (failure puts #N on cooldown for poll_interval)
        end
    end

    Note over DF: SIGINT/SIGTERM or --once batch done: stop dispatching, wait for workers (under --once, run one idle lifecycle pass), drain telemetry, remove runtime dir, release lock
    opt Normal --once completion
        DF->>DF: Print final counts, failure flags, quota and exit code
    end
```

---

## Automated PR Review

An optional read-only **Reviewer** agent can review each PR before a human sees it. It is **off by default**: without a `reviewer` block in `config.json`, PRs are opened ready for review and the worker goes straight to merge monitoring (see [Conflict Recovery](#conflict-recovery-during-publication-and-merge-waiting)).

### Agent Configuration (`coder` / `reviewer`)

Both roles use the same nested `AgentConfig` (`internal/config`). The legacy string form `"coder": "claude"` is still accepted: the string becomes `binary` and `provider` is inferred from its file name.

```json
{
  "coder": { "provider": "claude", "model": "sonnet", "effort": "high" },
  "reviewer": { "provider": "antigravity", "model": "gemini-4-neon", "max_rounds": 3 }
}
```

For every field, see the [configuration reference](./tool-setup.md#nested-coder-and-reviewer-configuration). The factory forwards `model` as `--model`. It forwards `effort` as `--effort` for Claude and Antigravity, or as `-c model_reasoning_effort="<level>"` for Codex.

The factory enables the reviewer when `reviewer` has a non-empty `provider` or `binary`.

The two roles are independent: any supported coder can be paired with any supported reviewer. For example, Antigravity can write the code while Claude reviews it:

```json
{
  "coder": { "provider": "agy", "model": "gemini-4-neon" },
  "reviewer": { "provider": "claude", "model": "opus", "max_rounds": 3 }
}
```

Here `agy` is normalized to `antigravity`. `dumb-factory` runs `agy` for the implementation, every review fix and the Milestone archive run, and `claude` for each review round. The PR gets the `agent:antigravity` label.

### Coder Harness Adapters

`SubprocessCoder` (`internal/runner/coder.go`) picks the adapter from the resolved coder provider. It shares provider normalization, temporary schema files and transcript logging with the reviewer (`internal/runner/harness.go`). An unknown provider fails before any process starts. The host requires `status`, an explicit `prUrl` (which can be null) and a non-empty `summary`. The strict Codex schema also requires the nullable `branch`, `prTitle` and `prBody` keys. The host rejects error envelopes and invalid payloads before publication.

| Provider | Default binary | Headless write-capable invocation |
|---|---|---|
| `claude` | `claude` | `claude -p --output-format stream-json --verbose --json-schema <schema> --permission-mode acceptEdits --allowedTools <tools> --max-turns 200 [--model] [--effort]` (prompt on stdin) |
| `antigravity` / `agy` | `agy` | `agy --output-format stream-json --json-schema <schema> --mode accept-edits --sandbox [--model] [--effort] -p=<prompt>` for inline input. See [Antigravity prompt transport](#antigravity-prompt-transport) for large prompts. |
| `codex` | `codex` | `codex exec --json -s workspace-write --ephemeral --output-schema <tmp>/schema.json -o <tmp>/output.json -C <worktree> [--model <model>] [-c model_reasoning_effort="<level>"] -` (prompt on stdin; result read only from `output.json`; temp files removed after the run) |

The Claude coder's default `--allowedTools` includes `Read,Edit,Write,Glob,Grep,Bash(git *),Bash(gh *),Bash(go *),Bash(gofmt *),Bash(golangci-lint *)`. The workflow skill directs the coder to work locally and leave branch pushes, PR creation and labels to the host. The same configured provider runs implementation, review fixes, conflict fixes and Milestone archival.

#### Antigravity prompt transport

Both roles pass prompts up to 120 KiB (12 KiB on Windows) as one `-p=<prompt>` argument visible to local process inspection. For larger prompts, the factory replaces that argument with `--input-format stream-json -p=` and writes one newline-terminated JSON user event (`{"event":"user","message":{"content":"<complete prompt>"}}`) to stdin. Both input forms keep stream-json output, the role's mode and schema, the sandbox and any configured model or effort. The 1 MiB host budget applies to the complete review prompt assembled with Git evidence.

### PR & Commit Attribution

Agent-authored work is marked in two places:

- **PR label (host):** after `gh pr create` succeeds, `publisher.publishPR` (`internal/delivery/publisher.go`) attaches `agent:<provider>` for the effective coder provider. It also labels explicit coder CLI settings with `model:<name>` and `effort:<level>` when the adapter forwards them. This applies to issue PRs and archive PRs alike. The label is created only if it is absent (never with `--force`), so existing or concurrently created labels keep their name, color and description. Labeling is best-effort and never fails the already created PR. Immediately before each label write, including the `model:` and `effort:` labels, the host reads a fresh snapshot of the PR through the same read-only call as the merge monitor and requires it to be the PR it just published: open, same repository and branch, targeting `main`, at the pushed head, in the Draft stage it was created in, with a complete label set, no `needs-human-review` or `automation-stopped` hold, and, for an archive branch, the matching Milestone. The first denied or unreadable check, including cancellation, skips every remaining label write; failures are logged as warnings. With an empty provider, no label is attempted.
- **Commit trailer (coder):** the workflow skills (`implement-issue`, `archive-milestone`) tell the coder to end each commit message with a `Co-Authored-By` trailer that names itself.

| Coder provider | PR label (color when created) | `Co-Authored-By` trailer |
|---|---|---|
| `claude` | `agent:claude` (`c5def5`) | `Co-Authored-By: Claude <noreply@anthropic.com>` |
| `antigravity` / `agy` | `agent:antigravity` (`1d76db`) | `Co-Authored-By: Antigravity <noreply@google.com>` |
| `codex` | `agent:codex` (`0e8a16`) | `Co-Authored-By: Codex <noreply@openai.com>` |

Label conventions:

- `agent:<provider>` on a **PR** names the coder that wrote it; the reviewer is not labeled (it is named in each round comment). `agent:ready` on an **issue** is the optional readiness gate (`issue_label`); the two never apply to the same kind of item.
- The `agy` alias always maps to `agent:antigravity`, so one provider never produces two labels.
- Red (`d93f0b`) is reserved for `automation-stopped` escalation and is never used for attribution labels. Labels created by hand keep whatever color they have.

### `Reviewer` Interface & Harness Adapters

`internal/runner/reviewer.go` defines `Reviewer.Review(ctx, prompt, workDir) (*ReviewResult, error)`, where `ReviewResult` holds `verdict` (`approve` | `request_changes`), `summary`, and `comments` (`file`, `line`, `severity`, `comment`). `SubprocessReviewer` enforces `ReviewerTimeout` (15 minutes), saves a per-round transcript (for example `<timestamp>-<random>-review-issue-<N>-round-<R>.log`) in `log_dir`, and validates the selected payload with `ParseReviewOutput`. The skill instructs reviewers to inspect and report findings. The coder applies fixes.

For headless Antigravity review the host rebuilds the evidence in the worker checkout each round. It supplies worktree status, commit history, tracked `AGENTS.md` and `openspec/config.yaml`, the contents of OpenSpec documents referenced by path in the issue body and the full `origin/main...HEAD` text diff. The reviewer is instructed to use this evidence without calling tools. Missing required files, Git errors, binary or empty patches, invalid text and prompts over 1 MiB stop review before the harness runs and trigger escalation in the ordinary Draft loop.

| Provider | Default binary | Headless read-only invocation |
|---|---|---|
| `claude` | `claude` | `claude -p --output-format stream-json --verbose --json-schema <schema> --allowedTools "Read,Glob,Grep,Bash(git diff *),Bash(git log *),Bash(git status *),Bash(git show *)" --max-turns 50 [--model] [--effort]` (prompt on stdin) |
| `antigravity` / `agy` | `agy` | `agy --output-format stream-json --json-schema <schema> --mode plan --sandbox [--model] [--effort] -p=<prompt>` for inline input. See [Antigravity prompt transport](#antigravity-prompt-transport) for large prompts. |
| `codex` | `codex` | `codex exec --json -s read-only --ephemeral --output-schema <tmp>/schema.json -o <tmp>/output.json -C <worktree> [--model <model>] [-c model_reasoning_effort="<level>"] -` (prompt on stdin) |

### Streaming progress and usage metrics

Both `SubprocessCoder` and `SubprocessReviewer` accept an optional `OnProgress` callback. A per-provider decoder (`internal/runner/stream.go`, `agy_stream.go`) reads stdout line by line and forwards short, sanitized activity labels (for example `tool Bash`), the current turn when known and a timestamp. Prompts, tool arguments and model text never reach the callback. Progress never substitutes for the final result:

- **Claude** uses one `type=result` envelope for the structured payload and reported usage, cost and turns. Streams with a missing, duplicate or invalid result fail. Output with no stream events can be parsed as a legacy JSON payload.
- **Antigravity** uses one terminal `event=result` record. Its nested `result` must report success and have no denied actions. The host reads any reported usage, cost and turns from that result. Inline runs with no stream events can be parsed as a legacy JSON payload.
- **Codex** uses `--json` stdout events for progress and sums input/output token usage from `turn.completed` records. The structured result comes exclusively from the `-o` file. A missing, empty, oversized or invalid file, or a `turn.failed` event, fails the run. The temporary schema and output files are removed after the run.

Each stdout record is bounded by `harnessLineLimit` (16 MiB). Longer records are drained and skipped, so an oversized progress record cannot hide a later result, while an oversized terminal record fails validation. Raw output, including skipped records, stays in the transcript. `CoderResult.Metrics` and `ReviewResult.Metrics` hold optional turns, input tokens (Claude cache reads and writes included), output tokens and USD cost; a value the provider did not report stays `nil`, distinct from a measured zero.

### Draft PR Review/Fix Loop

After a repair or review fix push, GitHub may briefly report the immediately previous published commit. The host retries verification after 1, 2 and 4 seconds while GitHub reports that SHA and the expected commit remains unchanged. If GitHub still reports the previous SHA, the host stops the current workflow without writing to the PR. These checks consume no review rounds and can be canceled. Verification after a verdict and immediately before Ready remains single-attempt.

`internal/delivery/review_loop.go` runs in the issue worker after the host publishes the PR as a **Draft** (`gh pr create --draft`), in the same worktree and on the same branch:

1. Build the review prompt: `reviewer.skill` + round `R/max_rounds` + PR URL + branch + issue details (with Milestone).
2. Run the reviewer and post a round comment (`formatReviewComment` over the reviewer's `runner.ReviewComment` values: provider, model, verdict, summary, findings) with `gh pr comment`.
3. **`approve`:** the host re-checks mergeability against refreshed `origin/main` (a repaired conflict invalidates the approval and repeats the review on the new head), then `gh pr ready` promotes the Draft and the worker monitors the PR until a human merges it.
   `gh pr ready` is attempted once. If it returns an error, GitHub may still have applied it, so the host makes one fresh read (no retry) before deciding. It accepts the approval, as after a clean Ready, only if the PR passes the usual admission with Draft status false: the same identity, repository branch targeting `main`, no hold, a complete label set and exactly the reviewed head. Then it records the PR as Ready for the conflict monitor and posts nothing more. A merged or closed PR ends the loop without writes. Any other result, such as an unreadable PR, a changed head or labels, or an identity mismatch, is not accepted and goes to the escalation below, whose eligibility guards stay unchanged: a PR that is no longer the reviewed Draft receives no note or label. Another actor who marks the same reviewed head Ready in that window is indistinguishable from a lost response and is accepted.
4. **`request_changes` with rounds left:** re-run the coder with the original workflow prompt plus the findings, instructed to stay on the current branch; then `git.PushBranch` verifies that the clean checked-out branch is still the published branch and that `origin` is the configured repository, and pushes the verified fix SHA with an explicit `<sha>^{commit}:refs/heads/<branch>` refspec. The next round verifies the published SHA before review.
5. **Escalation:** if the last round still requests changes, or the reviewer, fix coder, branch check, push, or `gh pr ready` fails and the PR is not confirmed Ready at the reviewed head, the worker posts an escalation comment, adds the `automation-stopped` label (created if missing, best-effort), and leaves the PR as a Draft.

The factory preserves manual `needs-human-review` labels. Automatic assignment is reserved for a future Change Risk score strictly above the configured threshold. Missing or equal scores do not qualify. A quota pause keeps findings and the pending step without applying either label.

After escalation the worker removes its worktree and releases the slot **without** a failure cooldown and without waiting for merge: the open Draft PR still claims `#N`, so the issue is not picked up again until a human resolves it. Canceling the context (`SIGINT`/`SIGTERM`) stops the loop without escalating.

An operator can explicitly resume an eligible interrupted review with `dumb-factory resume --pr <number>`. Admission, recovery evidence and bounded continuation are defined in the [PR review resume specification](../openspec/specs/pr-review-resume/spec.md).

#### Resuming a fix after review comment readback

For a covered ordinary `request_changes` verdict at the recorded SHA, fresh history can confirm a review comment whose effect is pending or missing. `DecideResume` uses the ordinary marker and exact body checks, rejects competing and superseding reviews, and carries the matched comment ID in the Fix decision. The checkpoint revalidates that decision, then records the confirmed ID and starts the fix in one revision-checked save. Restart requires the same confirmed comment in the strict fix phase. Dispatch, quota retry and the result save each require fresh authorization. The result is a preserved local commit with an undispatched push effect.

The readback path also accepts an unheld verdict at a repaired head when fresh history proves the carried reviews and confirmed repairs. After a fix with repairs before or after it, the next review starts at the exact final tip and carries the settled chain and prior review body digest through restart.

#### Publishing a stored review comment

`ResumeEvidenceAuthorizer.PublishReview` handles a covered unheld verdict or an eligible technical handoff approval at its authorized head under the caller's repository ownership and PR admission. To post, it requires an `Absent` comment intent. The ordinary writer can save one when shutdown skips its GitHub call. An eligible review started by resume after a confirmed preserved Developer push saves one atomically with the verdict. Under the ownership and PR record locks, the executor compares the exact record revision, revalidates the head, account, claim and eligibility through `DecideResume`, and saves `Pending` before dispatching one `gh pr comment`. Revalidation and dispatch have separate deadlines under the caller's context. The executor renders the marked body from the stored verdict, including the recorded reviewer and round budget.

For unheld fix chains, publication provenance starts with an eligible preserved fix from round one. The checkpoint opens a fresh review and saves the previous round's exact confirmed comment and push in `resume_fixes`. The comment ID, marker, author and full marked body digest bind the request for changes. Each later unheld fix extends the chain by one round. The chain establishes which comments preceded the current review, including when comments share a creation second. The checkpoint verifies the chain at start and at verdict save. Publication and pending readback require every carried comment to remain exact and unedited and refuse unexplained review or escalation evidence.

An unheld preserved fix from a later inherited round, or a first unheld fix with history that cannot establish publication provenance, can still be confirmed under the ordinary push and review gates. Its next review saves an evidence-only verdict. An ordinary push or inherited review start also remains evidence-only because it can outlive failed ordinary checkpoint saves while a comment is still in flight.

A command success and a lost response both require fresh evidence of exactly one unedited comment with the exact marker and body by the bound account. The same read can settle the matching `Pending` effect after a restart. For a repaired round, both posting and readback require proof of the carried reviews and confirmed repairs. A missing predecessor, competing review or unexplained escalation on a head in the chain blocks the step. The executor saves the exact comment ID by revision and reauthorizes before returning the next Fix or Promote. GitHub reads and writes are separate operations, so a change after the final preflight can block confirmation after the post. Ready and label cleanup remain outside this library executor.

#### Resuming review after a technical stop

The local resume checkpoint can adopt a covered `request_changes` record with a confirmed review comment, escalation comment and `automation-stopped` attach. `StepStarted` revalidates the handoff and atomically saves the fix phase and an optional `resume_handoff` field with the escalation comment ID and label event ID. The store binds those IDs to the original head, round, verdict and effects through the existing record revision check. Older records load with the field unset.

`StepDone` records the verified fix and its exact local ref. A fresh decision re-proves the original handoff and matches both IDs. An undispatched fix at the original head selects `PushFix`. At the exact fix SHA the decision can identify the next review, whose checkpoint requires the push confirmation.

The next review starts only after fresh authorization finds that exact fix SHA as the PR head and proves the original confirmed review, escalation and label. When the Developer failed on a repaired head, the checkpoint also keeps the confirmed repairs and earlier reviews in `previous_repaired_fix`. The ordinary writer ends at the stop, so the only subsequent push this handoff can explain is the exact resumed fix.

The review uses the lower of the recorded and configured round budgets. One revision-checked save starts the next round and stores the original head, fix SHA, review comment ID, digest of the marked review body and escalation reason in `resume_handoff.landed_fix`. A restart re-proves the original comments, label event and any carried repairs. The verified worktree runs the reviewer at the landed SHA. The verdict save retains the proof. Only a fresh approval from an eligible preserved push can add a publication intent.

A reviewer failure after a verified repaired round start is resumable at the same head and round. The checkpoint binds the original escalation and label event, keeps the ordered repair and review effects, and re-proves them before dispatch and result save, including after restart. A conflict gate failure before a verified start leaves a plain escalation and lapses the old record. Human holds, superseded evidence and unproven effects require manual handling. A repaired predecessor still requires manual publication and cleanup.

The repaired Fix checkpoint covers a Developer error, an unsuccessful result or an unexpected branch report after the verified fix start. A retry rebuilds the prompt from the original findings and requires a clean checkout of the original PR branch at the reviewed SHA. If the local PR branch is ahead of or has diverged from that SHA, checkout refuses before Developer dispatch and preserves the local branch and commits for manual handling. This includes an unpublished commit made on the original PR branch before the ordinary Developer failed. The reported branch and any work on it stay outside the recovery proof. A failed push lapses ordinary recording. A change to the published head or PR branch calls for human handling.

For a legacy Draft such as #116, explicit resume requires the original unedited request for changes, the matching technical fix failure and the sole automatic hold event. Before running the Developer, `StepStarted` revalidates the evidence and creates a record only if the PR still has none. It saves the repository, PR, branch, issue, reviewed SHA, round, recorded budget and structured findings. The `resume_handoff.legacy_fix` binding keeps both comment IDs and exact body digests together with the original hold label and event ID. The old comments and label remain historical evidence. The record's first effect is the undispatched push saved by `StepDone` for the exact preserved fix commit.

At the exact remote fix SHA, `StepStarted` re-parses the original pair at the reviewed SHA and re-proves the same hold event from fresh history. One revision-checked save starts the next round and keeps the original `legacy_fix` evidence with both SHAs in `landed_fix`. The checkpoint records whether this review followed the confirmed preserved push. After restart the same proof authorizes the reviewer on that verified head, using the lower of the recorded and configured limits.

A fresh approval after that confirmed preserved push saves its verdict and `Absent` comment intent together. Previously saved verdicts and requests for changes still require manual handling. Before dispatch and on readback, publication re-proves the exact legacy pair, original hold event, account, budget, current eligibility and landed fix SHA. For a matching `Pending` or `Confirmed` intent, it excludes only the uniquely matched, unedited approval from the original handoff chronology check. The approval must follow the hold event and match the exact marked body and any confirmed ID. All other comments and hold events remain in the proof. A missing pending comment, edits, a competing review, a marker copy or changed hold evidence stops continuation. A confirmed approval returns Promote with the original handoff proof and exact comment ID. The Draft and hold label stay in place.

#### Completing a record-backed technical handoff

For a covered stop with a confirmed preserved Developer push and no carried repairs, the next round starts with immutable landed-fix provenance and the authenticated GitHub account. The checkpoint saves a fresh approval with its own `Absent` intent. An inherited verdict or a new request for changes remains local. The store permits only the guarded comment dispatch to consume the absent intent.

`PublishReview` re-proves the original marked request for changes, escalation and sole automatic `automation-stopped` addition, including the complete label history and bounded promotion timeline. The same proof binds the preserved fix SHA, PR, branch, issue claim, account and effective round budget. During readback only the exact pending or confirmed approval, posted after the hold event, can pass the original chronology check. Other comments, review changes and interventions still apply. The label stays in place until the approval ID is durably confirmed.

`PromoteRecordedHandoff` shares the legacy cleanup journal and executor. Each guarded write rechecks the exact record and fresh evidence under repository ownership. The executor removes only the technical label, confirms the exact removal event, and then sends Ready once. A restart can confirm either pending write with the matching event and current state. Retirement requires verified Ready on the same head and a final proof under the record lock. A hold added or reapplied before the final preflight blocks the write. GitHub does not offer a conditional label-removal or Ready operation. See the [review record timing limits](./operations.md#review-records).

#### Publishing a preserved fix

`ResumeFixPush` executes one `PushFix` under repository ownership. The local branch and `refs/dumb-factory/preserved/resume-fix-<sha>` must both directly name the recorded commit, which must strictly descend from the reviewed head. A checked-out or reserved branch, changed ref, divergent history, or unverifiable origin stops publication. The executor verifies the exact old branch SHA on origin. With repository ownership and the exact absent record revision locked, it revalidates the PR, claim, holds, branch, mergeability, budget and local refs. Only then does it save the pending effect and dispatch under the same locks. A failed or canceled preflight leaves the absent intent available for a fresh request.

The Git adapter sends one pinned, non-force branch update using a command-local remote. A private `pre-push` hook checks the actual destination, the single advertised branch update and its old and new object IDs. Git's receiver compares the old ID again when updating the branch. A probe must prove the same Git can execute the hook before dispatch. The push leaves the preserved ref and local branch in place.

Either a success or a lost response requires fresh GitHub authorization at the exact fix SHA and an exact origin read before confirming the effect. A restart can perform those reads and confirm the effect without another push. An unchanged old SHA cannot settle a pending effect. A failed checkpoint, cancellation or incomplete evidence stops continuation. The next review still requires its own checkpoint and preserves prior repair and handoff evidence. GitHub eligibility and Git transport are separate operations, so a change after the final eligibility read can block confirmation after the push. [Git pre-push hook](https://git-scm.com/docs/githooks#_pre_push), [Git pack protocol](https://git-scm.com/docs/gitprotocol-pack)

#### Continuing an admitted PR through Ready

`Delivery.RunResume` starts with the repository, PR number and SHA observed by the operator. The caller holds the repository lock and reserves the issue and PR for the entire call. Each local Fix or Review uses the normal Developer or read-only reviewer, the shared provider gate and the durable resume checkpoint. The next decision must come from fresh authorization of the exact result the checkpoint saved. Only confirmation of a preserved fix on both GitHub and origin lets the live request advance to a new head. The request keeps the original account, branch, issue claim and effective round budget.

The delivery loop confirms an exact pending review comment before starting its fix or promotion. An existing held or unheld promotion journal goes directly to its dedicated reconciler, which can read back a removal or Ready transition even after the eligibility for a new Draft review has ended. Every external effect still uses its own guard and positive readback. A missing event, unexpected state, canceled step or unsupported verdict ends the request. The loop is bounded by the remaining rounds, with quota waits handled inside the current local step. Success means verified Ready and record retirement. For continuous runs, the mailbox polls every second on a separate goroutine. Bounded preflights read remote evidence, including the read-only promotion reconciler when a journal already exists. The scheduler rechecks capacity, quota, cancellation and deadline at admission. Its short reservation uses the same slot and issue registry as discovery and idle work and the same PR registry as publication, idle repairs and merge monitors. Discovery rechecks live claims after remote reads, so a stale result cannot dispatch an issue already reserved for resume. The idle pass and all worker reservations exclude each other.

The admitted worker keeps its preflight identity binding and revalidates before taking any step. It continues into the existing merge monitor after Ready using the same PR reservation. A failed mailbox reply does not roll back admission or replay a request. One run trace covers admission, resumed steps, quota pauses and merge monitoring, including any later conflict repair. The monitor retries inconclusive claim reads and checks the PR snapshot for merge or closure. Conflict reports require fresh evidence for the same branch, head, open issue claim and eligible attribution before each write. Shutdown withdraws the generation and drains all mailbox reads and workers before closing telemetry, cleaning worktrees and releasing ownership.

`resume_cli.go` verifies the current checkout against the configuration and obtains the requested PR's full SHA in a fresh read. Only lock contention sends that SHA to the local mailbox. The client submits once and waits for a matching admission reply. With the lock acquired, the CLI runs `Delivery.RunResume` synchronously in one slot and stops on quota exhaustion. The foreground run records a terminal outcome through the single telemetry writer and cleans up its own disposable worktrees before releasing ownership.

### Conflict Recovery During Publication and Merge Waiting

Parallel branches start from the same `origin/main`, so one merged PR can make another conflict (for example two tasks marking adjacent OpenSpec checkboxes complete, as in PRs #68 and #70). The host checks and repairs this itself (`internal/delivery/conflict.go`, `merge_monitor.go`, `conflict_resume.go`, with the local Git checks in `internal/git/merge.go` and `internal/git/resolution.go`):

1. **Gate.** Before publishing an issue or archive branch, before each review handoff and immediately before `gh pr ready`, the host verifies the clean local checkout, refreshes `origin/main` through the repository’s shared worktree manager and runs `git merge-tree --write-tree` on the verified base SHA and local head SHA. The merge check leaves the index, worktree and refs untouched. Exit status `1` is a conflict. Any other failure is a check error: it is retried up to 3 times with a growing delay and never starts a repair. A branch that is only behind main is clean and needs no repair.
2. **Repair.** On a confirmed conflict the coder runs on the same branch with instructions to `git merge --no-ff --no-edit <base>` locally, preserve both sides' independent edits (for example every `- [x]` task), re-run the `AGENTS.md` checks and commit. Before running it on a published branch the host verifies that the PR head is still the local head. Afterwards it requires a clean checkout of the same branch and a new head that descends from both the previous head and the base, merges cleanly, adds no conflict markers and keeps every OpenSpec task completion present on either side. The host stops if the local head changes after resolution verification and sends only the verified commit with the non-force refspec `<sha>^{commit}:refs/heads/<branch>`. The limit is three logical repairs in one factory process. Repairs spent before publication count toward the resulting PR's budget. Publication, review, active merge monitoring and idle reconciliation share the budget and the expected published head, including after worktree cleanup. A coder call skipped by the provider gate spends no repair attempt. An admitted repair spends one attempt, including any retries of that repair after a quota pause. Review rounds and technical merge-check retries are counted separately. A factory restart starts a new budget.
3. **Monitor.** Issue workers and archive waits use one merge monitor in `internal/delivery`; its `PROutcome` (`PRMerged`, `PRClosed`, `PRCanceled`) is the result of a wait. It reads state, head, base, mergeability and labels together. Merged and closed are handled first. `UNKNOWN` mergeability and failed reads are retried with a backoff that doubles up to `poll_interval`. On `CONFLICTING` the monitor confirms the factory still owns the PR (same-repository head branch, `main` base, head equal to the factory's head) and confirms the conflict locally. With review configured it returns the Ready PR to Draft (`gh pr ready --undo`), repairs, and repeats the configured review on the new SHA before Ready. Without review the pushed repair is monitored further.
4. **Stop.** An external head change, uncertain ownership, a resolution that needs human judgment, a failed Draft/push or an exhausted repair budget stops automated writes. The host posts a fixed escalation comment, adds `automation-stopped` and releases the slot (`workEscalated`). Both `automation-stopped` and manually applied `needs-human-review` hold conflict repairs. They are never repaired, even while waiting for merge.
5. **Archive PRs** use the same gate before publication and the same monitor while the lifecycle waits for merge. Repairs check the archive branch out in a fresh `repair-pr-<N>` worktree. Archive PRs have no review.

6. **Resume after slot release.** During idle reconciliation the host lists open PRs and checks every Ready factory PR (with an `agent:*` label, a same-repository head, a `main` base and neither an `automation-stopped` nor a `needs-human-review` label) that no worker or lifecycle monitor is watching. This covers, for example, a handed-off Draft that a human promoted, or PRs left over from a restart. A conflicting PR is repaired in a fresh worktree (`WorktreeManager.PrepareBranch` fast-forwards the local branch, refuses to reset local commits and refuses branches checked out elsewhere) and re-reviewed. Idle reconciliation remembers heads it has already repaired or escalated. The shared PR registry permits one active owner at a time and retains the budget and expected head for the next owner. For an existing PR whose head this process has not tracked, monitoring can establish an expected head from the eligible PR it observes.

Immediately before a Draft or Ready transition, a conflict or review-fix push, or resuming an interrupted coder or reviewer, the host re-reads GitHub. It requires the same open PR, same-repository branch targeting `main`, expected published commit and Draft status, and a complete label set free of holds. Archive branches must match their milestone exactly. Recovered repairs preserve the label set that proved `agent:*` attribution. Attribution on host-published PRs remains best-effort. Recovered archive Drafts are observed until merge or closure. The host checks eligibility separately before posting an escalation comment and again after preparing the stop label, immediately before attaching it. A failed read before a push is retried a few times with the same prepared commit; a denied admission is never retried. A verified external head change can be reported on an otherwise eligible PR.

The host never force-pushes, merges a PR or rewrites history. Cancellation is honored between every step.

A published or fix push whose response is lost is reconciled once inside `internal/git` (see the `internal/git` row below): the host re-verifies `origin` and reads the exact branch ref from the remote, and treats the push as done only if it lists the pushed commit. The read cannot tell our write from another actor pushing the identical commit to the same branch; the resulting remote state is the same either way, so this is accepted. With several push URLs git may apply the update to some and fail on a later one; every URL must identify the configured repository, and the single read goes to the fetch URL, so it confirms the repository state, not each push URL.

A `gh pr create` that returns an error or prints no URL may still have created the PR. The create is never repeated. While the caller is active, `publisher.publishPR` makes one GraphQL read (`github.Client.ConfirmCreatedPR`: the authenticated `viewer` and the open PRs for that head branch and base, `first: 2` with `pageInfo`) and then one fresh PR snapshot through the same `publishedLabelGuard` that authorizes label writes. It continues as after a success, including labeling, only if exactly one candidate exists on a single page and every piece of evidence is present and exact: a repository-owned open PR from the pinned full head commit into `main`, the requested Draft state, title, body and Milestone title (no Milestone when none was requested), `viewer` as author, and a creation time inside the window of the create call (host clock before and after it, widened by 2 minutes). Missing, null, ambiguous or unreadable evidence, a hold, an incomplete label set, a moved head, an archive PR whose Milestone differs from its branch, and cancellation at any boundary return the original create error with no write, no label and no comment. Neither the error nor GitHub's output is logged. A successful create makes no extra read. Limits: a PR with identical content from the same account created in the same window cannot be told from ours; the lookup matches the head branch name only, so a same-named fork branch makes the result ambiguous (fail closed); a create that made the PR but failed to attach the Milestone is not adopted; body text that GitHub normalizes (for example line endings) is not adopted; a token without `viewer` access (for example a GitHub App) never confirms.

A `gh pr comment` (review and escalation comments) that returns an error may still have posted. The post is never repeated. While the caller is active, `github.Client.CommentPR` makes one GraphQL read (the authenticated `viewer` and the newest 50 comments of that pull request with `totalCount`) and succeeds only if the response names exactly the same repository, URL and number and exactly one comment inside the attempt window (host clock before and after the post, widened by 5 seconds for timestamp precision and clock skew), on a page that holds exactly `min(totalCount, 50)` comments with an author on each was written by `viewer`, has exactly the posted body and was never edited. Missing fields, an unreadable or partial result (the newest 50 do not reach back before the window), stale, future, foreign, edited or duplicate matches, a failed read and cancellation return the original error. Bodies are never logged. A successful post makes no extra read. Limits: the same account posting the identical body in the same window (for example two factory processes) cannot be told apart; a body GitHub normalizes (for example line endings) is not confirmed; a token without `viewer` access never confirms; a skewed host clock only makes the result inconclusive.

#### Shared publication path

Issue and archive publication share `internal/delivery/publication.go` (R14); do not copy its steps into a third scenario. After the scenario verifies the checkout and any coder-supplied PR with `publisher.verifyPublication`, `publish` runs the rest in one fixed order:

1. **Track a supplied PR first.** A PR the coder supplied is acquired in the shared PR registry before its first gate (`conflictRepairer.trackPR`), so no other owner can repair it meanwhile. If another owner already watches it, nothing is gated or written.
2. **Gate.** `ensureClean` checks the head against refreshed `origin/main` and repairs a confirmed conflict. Only `gateClean` and `gateRepaired` continue; any other result is returned to the scenario unmapped, and a supplied PR stays tracked so its owner releases it.
3. **Create.** Without a supplied PR the host calls `publisher.publishPR` for exactly the gated head (`ExpectedHead`), then requires the URL `gh` printed to be a pull request of the configured repository (a malformed or foreign URL is an error, never tracked) and tracks the new PR with the repairs already spent on the branch. Draft, issue number, milestone, title, body and attribution are explicit parameters of the request. The only fallback is in `publishPR`: an Issue without a milestone in the request has its milestone looked up from the issue number, which archive requests (issue number 0) never trigger.
4. **Hand off.** The result carries the PR URL, the gated head and the registry entry to release. The shared repair budget and expected head live in that entry, so review, merge monitoring and idle repair continue from them.

What intentionally differs, and stays outside the shared path:

| | Issue (`issueWorker.publishIssue`) | Archive (`archiveRunner.publishArchive`) |
|---|---|---|
| Lifetime | The slot's worker and numbered worktree; released when the worker ends. | The lifecycle's named `archive-milestone-<M>` worktree, kept across a quota pause; the Milestone stays open on any failure. |
| Draft stage | Drafts when a reviewer is configured, for both supplied (required) and created PRs. | A host-created archive PR is Ready and is never reviewed. A supplied or recovered Draft is only observed until merge or closure: it is not gated for repair here and is returned untracked. |
| Supplied PR admission | Verified identity from `verifyPublication`. | Also a fresh snapshot: Milestone number, `spec/archive-milestone-<M>` branch, head, and `agent:*` attribution. A Draft or otherwise ineligible one is returned as it is, untracked. |
| Created PR | `Closes #N` and the issue's Milestone. | No closing keyword and no milestone lookup (issue number 0); the Milestone is attached by title. |
| Unresolved conflict | A supplied PR is escalated (comment, `automation-stopped`); a never-created PR is withheld without a GitHub write. Maps to `factory.WorkResult`. | The same reporting, with identity and attribution rechecked before each write. Maps to an error, so the Milestone enters its cooldown. |
| Quota pause | Resumes after revalidating that the issue is still open and unclaimed. | Resumes after revalidating Milestone eligibility and any archive PR opened meanwhile. |

---

## Feature & Milestone Lifecycle Automation

After every Task in a Feature and Milestone is merged, `dumb-factory` can optionally finish the remaining lifecycle steps: close completed parent Features, archive the Milestone's OpenSpec changes through a dedicated PR, and close the `release/X.Y.Z` Milestone, which triggers the GitHub Actions release workflow. Everything is **opt-in** and **off by default**.

### Configuration

| `config.json` field | Type | Default | Effect |
|---|---|---|---|
| `auto_close_features` | `bool` | `false` | Close open `type:feature` issues whose child tasks are all `CLOSED`. |
| `auto_close_milestone` | `bool` | `false` | Close open `release/*` Milestones with `closed_issues > 0` and `open_issues == 0`. |
| `auto_archive_openspec` | `bool` | `false` | Only with `auto_close_milestone`: archive still-active OpenSpec changes via a PR before closing the Milestone. |
| `archive_skill` | `string` | `.agents/skills/archive-milestone/SKILL.md` | Skill file (relative to the repository root) used as the archive coder prompt. |

The reconciler (`release.Reconciler` in `internal/release`) is wired into the coordinator only when `auto_close_features` or `auto_close_milestone` is `true`.

### Idle Lifecycle Reconciliation

```mermaid
sequenceDiagram
    participant DF as Coordinator (onIdle)
    participant GH as GitHub (via gh CLI)
    participant Git as Local git (origin/main)
    participant WT as worktrees/archive-milestone-M
    participant Agent as Headless Coder (archive_skill)
    participant Human as Reviewer

    Note over DF: Runs only when 0 slots are active and no workable issue was found

    opt auto_close_features
        DF->>GH: List all issues (open + closed)
        loop Each open type:feature issue F
            DF->>GH: GraphQL subIssues of F (all pages; failure keeps F open)
            DF->>DF: Children = body checklist "- [ ] #N" + "Part of #F" + subIssues
            alt No child tasks
                DF->>DF: Skip (empty-feature guard)
            else Any child lacks confirmed closure
                DF->>DF: Log unconfirmed children, keep F open
            else All children CLOSED
                DF->>GH: Comment child list + close F
            end
        end
    end

    opt auto_close_milestone
        DF->>GH: List open release/* Milestones
        loop Each Milestone M with closed_issues > 0 and open_issues == 0, not on cooldown
            opt auto_archive_openspec
                DF->>GH: List M issues; read M description + Feature bodies
                DF->>DF: Extract openspec/changes/NAME references
                DF->>Git: RefreshMain + git ls-tree <fetched-SHA> openspec/changes/NAME
                alt Active changes remain
                    DF->>GH: Find open PR on head spec/archive-milestone-M
                    alt Open archive PR exists
                        DF->>DF: Reuse it (no duplicate coder run)
                    else No open archive PR
                        DF->>WT: PrepareNamed("archive-milestone-M") at origin/main
                        DF->>Agent: archive_skill + Milestone + change list
                        Agent->>WT: Branch spec/archive-milestone-M, sync specs, move changes to archive/, run checks, commit
                        Agent-->>DF: JSON {status, branch, prTitle, prBody, summary}
                        DF->>GH: git push + gh pr create --milestone M
                        DF->>WT: CleanupNamed (always)
                    end
                    loop Every poll_interval until MERGED or CLOSED
                        DF->>GH: gh pr view (archive PR)
                    end
                    Human-->>GH: Review & merge archive PR
                    alt PR CLOSED unmerged, coder/publish failed
                        DF->>DF: Leave M open, cooldown poll_interval
                    end
                end
            end
            DF->>GH: Close Milestone M (only after archive PR MERGED or no active changes)
            GH-->>GH: release.yml publishes release/X.Y.Z binaries
        end
    end

    Note over DF: If a Feature or Milestone was closed, re-poll immediately, otherwise wait poll_interval
```

### Safety Guards

- **Idle-only:** the reconciler runs inside the coordinator goroutine only when zero slots are active and the poll found no workable issue (and once more before exiting under `--once`). It never races with running workers or a partially merged batch.
- **Empty-feature guard:** a Feature is closed only when at least one child task is found (checklist `- [ ] #N` / `- [x] #N`, `Part of #F` in other issues, or native sub-issues) and every child is confirmed `CLOSED`. Native children in other repositories can satisfy the guard on their own. Child identity uses the repository and issue number, with case-insensitive repository matching. Closure comments list local children as `#N` and external children as `owner/repo#N`. Draft Features without children are skipped and logged.
- **Dispatch after merge.** Before filling a slot, the coordinator checks the issue state and counts GitHub reopen events. A closed issue or a failed check skips only that candidate. When a worker observes a merge, the coordinator remembers the count from dispatch for the lifetime of the process. Even if GitHub still reports the issue as open, it must have a newer reopen event to run again. After restart the fresh state check and open PR claims still apply.
- **Complete GitHub data:** issue, PR, Milestone, archive PR, `blockedBy` and sub-issue queries follow every REST page and GraphQL cursor before any decision. Native references keep their repository, so a sub-issue or blocker in another repository is judged by its own state. If a query fails, hits the page cap or returns a page without a cursor, the host logs a warning and defers the affected issue, Feature or Milestone. It falls back to text references only when GitHub reports `blockedBy` or `subIssues` as an unsupported field.
- **Eligible Milestones only:** titles must start with `release/`, and the Milestone must have `closed_issues > 0` and `open_issues == 0`, so new empty Milestones are never closed.
- **Active-change check on `origin/main`:** OpenSpec change names are taken from the Milestone description and its Feature bodies (`openspec/changes/<name>`, excluding `archive`). Each pass strictly refreshes `origin/main` and checks every change directory at the same returned commit. When all referenced changes have already been archived, the Milestone closes directly without an archive PR.
- **Duplicate archive PR reuse:** archive PRs always use branch `spec/archive-milestone-<M>` and worktree `archive-milestone-<M>`. After a restart an existing open PR on that branch is reused, so no second coder run or PR is created.
- **Close only after merge:** the Milestone is closed only when the archive PR is `MERGED`. If the coder fails, publishing fails, the coder uses another branch, or the PR is closed unmerged, the Milestone stays open and is placed on cooldown for `poll_interval`.
- **Uncertain close:** if closing the Milestone returns an error, GitHub may still have applied it. While the pass is active, the host makes one fresh read of the same Milestone and counts it as closed only if the number and title match the listed Milestone and its state is `closed`. That ends in an ordinary success with no cooldown and no further archive, listing or close write. A still-open, unknown or mismatched Milestone, a failed read or a missing reader keeps the failure and the cooldown. Cancellation before or during the read ends the pass silently. The close is never retried in the same pass. Another actor closing the same Milestone in that window is indistinguishable from a lost response and is accepted.
- **Human review stays mandatory:** archive PRs are never merged automatically; the archive PR is created without `Closes #N` and attached to the Milestone.
- **Offline archive coder:** like issue coders, the archive coder makes no network calls; `git fetch`, `git push`, and `gh pr create` run on the host.

---

## Runtime Directory & Worktrees

Every `dumb-factory` process creates its own runtime directory under the OS user cache directory (`os.UserCacheDir()`), falling back to `os.TempDir()` only if the cache directory cannot be resolved. No path setting is needed in `config.json`, and nothing is written inside the target repository's working tree.

```text
<os.UserCacheDir()>/dumb-factory/
  <owner>-<repo>/
    <YYYYMMDD-HHMMSS>-pid-<PID>/     # one per process (0700)
      worktrees/
        issue-<N>/                   # detached worktree per active issue
        archive-milestone-<M>/       # named worktree for an OpenSpec archive run (opt-in)
      progress/                      # reserved for a future change (not created yet)
```

| OS | `os.UserCacheDir()` | Example runtime root |
|---|---|---|
| Linux | `$XDG_CACHE_HOME` or `~/.cache` | `~/.cache/dumb-factory/acme-widgets/20261216-101500-pid-4242/` |
| macOS | `~/Library/Caches` | `~/Library/Caches/dumb-factory/acme-widgets/20261216-101500-pid-4242/` |
| Windows | `%LocalAppData%` | `%LocalAppData%\dumb-factory\acme-widgets\20261216-101500-pid-4242\` |

- **Isolation between processes:** the `<owner>-<repo>` segment separates repositories, and the `<timestamp>-pid-<PID>` segment separates concurrent (or restarted) processes for the same repository, even after PID reuse. A process only ever creates and removes its own run directory.
- **Isolation between slots:** each active issue gets `worktrees/issue-<N>`, created with `git worktree add --detach` at the verified commit fetched from `origin/main` (local `HEAD` if fetch fails and `origin/main` does not exist). Because the worktree is detached, the coder branches with `git checkout -b feat/issue-<N>-<slug> origin/main` and never needs to check out `main`, which the primary checkout may already hold.
- **Named worktrees:** non-issue workflows use `PrepareNamed`/`CleanupNamed` with a sanitized single-segment name (e.g. `archive-milestone-<M>`); `Prepare`/`Cleanup` for issues delegate to them with `issue-<N>`.
- **Shared `.git` safety:** the host uses one `WorktreeManager` per owned repository. Its mutex serializes main refresh and commit verification with branch preparation and worktree changes. Merge checks and archive tree reads use the returned SHA after the mutex is released. Other repositories run independently. Git commands from external processes and harnesses are outside this lock.
- **Cleanup:** a worker always removes its worktree (`git worktree remove --force`, then `os.RemoveAll` and `git worktree prune` as fallbacks) whether the PR was merged or closed, or the run failed, timed out, or was canceled. Transcript logs in `log_dir` are kept. On exit the process removes its own run directory.
- **Verified branch worktrees for review resume:** `PrepareVerifiedBranch` checks out an existing PR branch only when the fetched origin head equals the caller's expected SHA. It adds the worktree locked with a reason that carries a random per-attempt token, attached to the branch, and fast-forwards it with `git merge --ff-only` inside that worktree, so the branch never moves under another checkout. Before the merge it verifies that Git registers the checkout with this attempt's lock, that HEAD is directly attached to the branch at the starting commit and that the tree is clean, so a hook that switches the checkout to another branch never has that branch advanced. The lock keeps Git from moving, removing or pruning the worktree, also across restarts, and proves ownership together with a marker file holding the token in the worktree's private Git directory, which survives unlocking and disappears with the registration: after a failed or canceled `add` only a checkout registered with that lock is cleaned up, the marker is created exclusively in the private directory whose `locked` file was verified (and verified again afterwards), `Release` and `Close` start only on a registration with this attempt's own lock (the marker alone counts only during a half-done release that this attempt began with its own unlock; the lock is read again right before the unlock), the checkout directory must resolve to the registered private directory before the fast-forward, before any read and before the removal (a moved directory replaced by a clone is `Unproven`), and anything else that appeared at the path, such as a competing or replacement checkout (locked or not), is never touched, not even by `Close`, and is reported as an `Unproven` retention without advice to remove it. The lock is never lifted without a verified marker, the registration is checked again after the unlock and right before the removal, and after a failed or canceled step the lock is restored only on a registration proven to be this attempt's (a replacement, a missing marker or a failed read is `Unproven`). A checkout that survives a failed add or fast-forward (canceled, timed out, `exec.ErrWaitDelay` or a plain non-zero exit, which can hide a background hook) is retained untouched, also by `Close`, since a hook may still run in it. `Release` of a checkout whose directory is gone removes only that registration with `git worktree remove` and never prunes globally, and `Close` prunes only when no verified checkout was kept. Targeted resume uses `CloseWithoutPrune`; the legacy `Prune`, `CleanupNamed` and `PrepareNamed`/`PrepareBranch` cleanups still prune globally, and `PrepareNamed` and `PrepareBranch` refuse a path held by a kept or leased checkout before fetching or moving any ref, also when its directory is missing. `Release` never forces: it removes a checkout with no staged, modified, untracked or ignored files and no file hidden by assume-unchanged or skip-worktree, preserves commits missing from origin under `refs/dumb-factory/preserved/` (including commits only the worktree's HEAD reflog still reaches, such as work made on a detached HEAD before switching back; both the old and the new id of every `logs/HEAD` line count, and a reflog that is missing, empty, not understood or not of the files backend keeps the checkout), and keeps anything else, naming its path in a `*RetainedError`. If a cancellation or a failed removal comes after it lifted the lock, it restores its own lock with a fresh bounded context and never replaces another lock. A kept checkout survives `Close` (which reports it and any preserved ref but does not try to remove it again; only an explicit `Release` retries) and cannot be replaced by `PrepareNamed`, `PrepareBranch` or `CleanupNamed`, also through another name for the same directory. `PrepareBranch` also refuses a branch that any registered worktree is rebasing, bisecting or has reserved with `git rebase --update-refs`, read from Git's private metadata rather than the worktree directories, so a stale path of an unrelated worktree cannot fail it. The caller must stop every writer in a checkout before `Release` or `Close`, which read it once and then remove it; this package manages no processes. The scope is a private worktree owned by one worker, not a defence against another process rewriting Git's metadata, and a replacement that appears during a single `git` command is not seen. Before removing a kept checkout of this attempt by hand, save its HEAD and every commit that only its HEAD reflog reaches under local refs and verify them (read both ids of every line of `<repository>/.git/worktrees/<id>/logs/HEAD`, since `git reflog show` lists only the new ones; with the directory gone, also take the HEAD from `git worktree list --porcelain`) and only then run `git worktree unlock` and `git worktree remove` (not a global `prune`); an `Unproven` checkout is never removed on this account (see [archived resume task 2.2](../openspec/changes/archive/2026-12-21-resume-pr-review/tasks.md#2-targeted-continuation)).
- **Crash recovery:** at startup in continuous and `--once` modes, `dumb-factory` runs `git worktree prune` to drop stale worktree metadata left by crashed processes. Run directories from a hard kill (`SIGKILL`, power loss) never collide with new runs and can be deleted manually from the cache directory.

---

## Parallel Slots & Claim Tracking

- **Slot count:** `slots` in `config.json` (default `1`), overridden per run by `--slots <n>` (must be `>= 1`). With `slots > 1`, coder stderr goes only to the per-run transcript in `log_dir` to avoid interleaved terminal output, and every log line carries `slot` and `issue` fields.
- **One poll per tick:** the coordinator fetches claims and issues once per tick and dispatches up to the number of free slots, regardless of slot count.
- **No duplicate work:** an issue is skipped if it is already active in this process, on failure cooldown (`poll_interval`), or claimed by an open PR. A PR claims issue `#N` when GitHub lists it in `closingIssuesReferences`, its body contains `Closes/Fixes/Resolves #N`, or its head branch contains `issue-<N>`. Claims come from GitHub, so they survive restarts and also cover other `dumb-factory` processes; no labels are added or removed.
- **Milestone propagation:** the issue's Milestone title is added to the prompt as `**Milestone:** <title>` and passed to `gh pr create --milestone` when the host opens the PR, together with `Closes #N` for the Development link.
- **`--once`:** dispatches a single batch of up to `slots` issues, waits for all of them to finish (PR merged/closed or failure), runs enabled idle reconciliation once (skipped after failed discovery), drains telemetry, removes the runtime directory, releases ownership, logs the aggregate result and exits without retrying. The exit code is `1` if discovery, any worker (including a technical failure escalated to a human or a PR closed without merge) or idle reconciliation failed, otherwise `0`; a review that reaches `max_rounds` and hands the Draft to a human counts as success. See [Exit codes](../README.md#exit-codes).
- **Shutdown:** on `SIGINT`/`SIGTERM` the coordinator stops dispatching, cancels running workers, waits for them (`wg.Wait()`) so each worktree is cleaned up, then removes the runtime directory.

---

## Package Structure & Responsibilities

| Path | Responsibility |
|---|---|
| `main.go` | Composition root: CLI flags (`--config`, `--debug`, `--once`, `--slots`), `log/slog` setup, `SIGINT`/`SIGTERM` context cancellation, runtime directory setup, telemetry startup (state store, single writer, dashboard feed and the `telemetry` handle that closes them), construction of one `delivery.Delivery`, concrete wiring of `internal/factory` to GitHub, delivery and the idle steps, the final `--once` log line and the exit-code mapping. |
| `delivery_wiring.go` | The explicit mapping from `delivery.Result` and `delivery.IdleResult` to `factory.WorkResult` and `factory.IdleResult`. Delivery cannot import the scheduler, so every case is named here. |
| `resume_cli.go` | Resume argument parsing, checkout and head observation, mailbox dispatch on lock contention, and one foreground continuation under exclusive repository ownership. |
| `dashboard_wiring.go` | `--ui` validation and the dashboard feed that renders the offline `dashboard.html` and the optional live server from the writer's snapshots and the provider pause notices. |
| `release_wiring.go` | The explicit mapping from `release.IdleResult` to `factory.IdleResult`. Release cannot import the scheduler, so it is named here. |
| `internal/delivery` | Issue and archive delivery without a CLI or scheduler. `delivery.New` builds the dependencies every scenario shares exactly once (one PR registry with its repair budgets, one provider gate, one telemetry recorder) and exposes a narrow API: `RunIssue` (a `delivery.Result`), `ReconcileIdle` (a `delivery.IdleResult`), `RunArchive`, `WaitArchiveMerge` (returning a `PROutcome`, with the `ArchiveResumePlan`, `ArchiveResumeFunc` and `ErrArchiveNotNeeded` resume contract), `DispatchReady` and `ExhaustedProviders` (so `*Delivery` satisfies `factory.Gate` without importing it) and `Telemetry` with `ArchiveTrace`. Workflow internals stay private: `issue_worker.go` (prompt, numbered worktree, coder run, Issue publication policy, the review loop and merge monitor wiring), `archive_delivery.go` (named `archive-milestone-<M>` worktree, archive coder loop and prompt, archive publication policy, `waitForArchiveMerge`), `publication.go` (shared Issue and archive publication: gate, supplied-vs-created PR, PR tracking handoff, `issuePROptions` and `archivePROptions`), `publication_verify.go` and `publisher.go` (host-side publication verification, push, PR creation, attribution labels and review comment text; see below), `review_loop.go` and `agy_review.go` (Draft PR review/fix loop and `automation-stopped` escalation), `merge_monitor.go` (merge wait through `Client.FetchPRSnapshot`, the `PROutcome` result type with `PRMerged`, `PRClosed` and `PRCanceled`, `prRegistry` and `prRepairState`), `conflict.go`, `conflict_resume.go` and `conflict_admission.go` (conflict gate, repair and idle reconciliation), `pr_write_admission.go` (PR identity and label admission), `quota_pause.go` (`providerGate`) and `telemetry.go` (run traces recorded through the writer that the root owns). It imports `internal/config`, `git`, `github`, `hostcmd`, `runner` and `store`, never `main`, `internal/factory` or release code; `TestDependencyDirection` enforces this for its production and internal test files. Tests that cross it with the scheduler live in the external `delivery_test` package. |
| `internal/delivery/publication_verify.go` | Host-side publication verification (`publisher.verifyPublication`, `publisher.verifyReviewHead`): the local checkout is verified by `internal/git` (`Checker.VerifyCheckout`), then any coder-supplied PR (open, same repository and branch, same head SHA, base `main`, Draft for automated review) is verified through `github.Client.VerifyPR` before any GitHub write. The PR identity check, its types and errors live in `internal/github`. Local checkout, origin and branch-name validation live in `internal/git`. `verifyReviewHead` is covered by tests only; the review loop binds its rounds through its own `verifyPublishedHead`. |
| `internal/delivery/publisher.go` | Host-side `git push` and `gh pr create` (optionally `--draft`) after a sandboxed coder commits locally, ensuring `Closes #N` and `--milestone` (`publishOptions`, `ensurePRTitle`, `ensurePRBody`); `agent:<provider>` attribution (`CoderProvider`, `agentLabel`, `addAgentLabel`, reusing the `agentLabelPrefix`, `needsHumanReviewLabel` and `automationStoppedLabel` constants of the delivery package), each label write guarded by a fresh PR snapshot (`publishedLabelGuard`, read through `internal/github`); the review comment text `formatReviewComment`, which takes the reviewer's `runner.ReviewComment` values directly. A private `publisher` holds a `git.Checker` and a `*github.Client` built with the existing constructors (`newPublisher(gitRun, ghRun)`; no package-level runners, so independent publishers and parallel tests never share fakes). Delivery builds a production publisher (`productionPublisher`: `hostcmd.Git`, `hostcmd.GH`) where it verifies and publishes; there are no exported wrappers or runner aliases. `publisher.publishPR` calls `git.Checker.PushNewBranch` for the local checks and the push (which live in `internal/git`), then decides when to look up the milestone (best effort), builds the title, body and request (branch, base `main`, Draft) and calls `github.Client.IssueMilestone` and `CreatePR` (after an uncertain create, `publisher.confirmCreatedPR` does the single candidate lookup and guard read described above); every label write and every fresh pre-write PR read of `publishedLabelGuard` uses the same publisher's client (no guard result is cached across writes); command construction, output parsing and errors live in `internal/github`. Agent, model and effort labels are attached through `github.Client.AddPRLabel`; the PR comment, Ready and generic label writes also live in `internal/github`. |
| `internal/factory` | Scheduling and worker coordination without a CLI: the bounded `Pool` with its coordinator loop (claim and issue discovery through injected functions, slot assignment, failure cooldowns, dispatch, shutdown drain), `WorkResult`, the `--once` `Report` and `Result`, `IdleResult` and `CombineIdle`, and the narrow `Gate` interface that suspends dispatch. It owns the worker-done channel and starts the worker goroutines. `selection.go` owns issue-selection orchestration (`SelectIssues`): it lists open issues, applies the `internal/scheduling` policies, reads blockers and fresh dispatch state lazily and in the same API order, honors `Exclude`, the required label and the `Merged` reopen check, and stops on cancellation. It reads GitHub through the small `IssueSource` interface (`GitHubIssues` is the production adapter) so tests use offline fakes. It imports only `internal/github` and `internal/scheduling`, never `main`, delivery or release code, and has no knowledge of PRs, review or milestones. |
| `internal/release` | Opt-in idle Feature and Milestone reconciliation without a CLI, scheduler or slot. `release.New` builds one `Reconciler` from `Options` (configuration flags, repository, poll interval, the shared `*git.WorktreeManager`, the concrete `*delivery.Delivery` and an optional `*delivery.Telemetry`) and exposes `Enabled` and `Reconcile` (a `release.IdleResult` with the same `Changed` and `Failed` meaning as the scheduler's). Internals stay private: `feature.go` (Feature auto-close: native sub-issues, foreign repositories, textual children), `milestone.go` (Milestone eligibility rechecks around every step, active OpenSpec change references and verification on `origin/main`, per-Milestone failure cooldowns), `archive.go` (the archive run and its `delivery.ArchiveTrace` around `Delivery.RunArchive` and `Delivery.WaitArchiveMerge`, archive PR reuse, and the post-quota-pause recheck that implements `delivery.ArchiveResumeFunc`) and `release.go` (the `operations` seam over GitHub, git and delivery, and its production wiring). It imports `internal/config`, `delivery`, `git`, `github` and `hostcmd`, never `main` or `internal/factory`; `TestDependencyDirection` enforces this. It runs only while the scheduler holds all slots idle, so it needs no slot ownership. |
| `internal/scheduling` | Pure issue-selection policies (eligibility decisions, ranking, post-verification checks). `internal/factory` calls them while it orchestrates selection and the lazy blocker reads; they never touch I/O. |
| `internal/config` | Loading, saving (`0600`), defaults (`PollInterval`, `LogDir`, `Slots`, `EffectiveArchiveSkill()`), nested `AgentConfig` (`coder`, with legacy string support) and optional `ReviewerConfig` (`reviewer`, `max_rounds`), provider normalization, opt-in lifecycle flags, and interactive first-run setup for `~/.config/dumb-factory/config.json`. |
| `internal/git` | Per-process runtime directory under `os.UserCacheDir()`, detached worktree `Prepare`/`Cleanup` and `PrepareNamed`/`CleanupNamed`, mutex-serialized git metadata commands, startup `Prune`, and `Close` (removing the run directory). `WorktreeManager.RefreshMain` runs `git fetch origin main` in the caller's checkout and returns the verified SHA only when `FETCH_HEAD` agrees with `refs/remotes/origin/main`. The fetch and verification share the worktree mutex. Refresh, checkout preparation and local preserved-fix validation honor the caller’s context while waiting for the lock. Cleanup starts its independent timeout after acquiring the lock. Delivery and release use this strict path. Worktree preparation uses the same fetch and verification, with a local `HEAD` fallback only after a failed fetch with no local `origin/main`. The branch preparation methods run a multi-ref fetch under the same mutex. Local merge checks and the two verified pushes run through an injected `Runner` on a `Checker` (`NewChecker`; nil selects `hostcmd.Git`): `CheckMergeAgainst` (`git merge-tree --write-tree` on the pinned base and head commits), `VerifyConflictResolution` (history, clean merge, no conflict markers, OpenSpec task completions kept, including an archive move), `ResolveCommit`, `IsAncestor` and `IsCommitID`. The same `Checker` owns the local identity checks that gate publication: `VerifyRepository` (worktree root and origin, no network), `VerifyCheckout` (clean, attached, non-protected branch, verified HEAD commit and origin) and `VerifyRepairCheckout` (retained conflict repair: branch tip is the published head or a descendant, a merge in progress is tolerated), returning `VerifiedCheckout`. `push.go` holds the only two publishing paths, both on `Checker` and both sharing one private pinned `git push origin <sha>^{commit}:refs/heads/<branch>` without force (there is no exported unchecked push): `PushNewBranch` is the initial publication (`VerifyCheckout`, the optional expected head compared case-insensitively, a strict count of commits ahead of `origin/main` where a failing, unparsable or zero count refuses, the pinned push, then best-effort `git branch --set-upstream-to`, returning `VerifiedCheckout`), and `PushBranch` updates an existing branch (required valid branch name, `VerifyCheckout`, expected head, a count ahead of `origin/<branch>` where a failing count command still lets `git push` decide but an unparsable or zero count refuses, returning the pushed SHA). A push that returns an error may still have been applied, so while the caller is active the shared push verifies `origin` again and makes one `git ls-remote --refs origin refs/heads/<branch>` read of the remote itself (never local tracking refs). Only exactly one well-formed line for that full ref at the pinned commit counts as confirmation and the path then continues as after a successful push; a missing, unchanged, moved, malformed or ambiguous ref, a changed origin, a failed read or cancellation returns the original push error, and the push is never retried. Neither the push error nor the remote's output is logged. Every fetch and push URL of `origin` must identify the configured `github.com` repository (`ParseGitHubRemote`); origin errors never echo remote URLs or git stderr. `ValidateBranchName`, `BranchRef`, `IsFullCommitSHA` (accepts upper-case digits GitHub may report) and `IsCommitID` (lower-case only) are the shared branch and commit validation. Package-level wrappers (including `PushBranch`, which delivery uses directly) run on the production `hostcmd.Git` runner, and `internal/runner` builds a Checker from its injected git runner for the workflows it keeps. `internal/git/gittest` builds isolated real repositories for tests. |
| `internal/github` | Transport and reads via `gh`: paginated open-issue listing (with Milestone, `OpenIssues`), fresh dispatch state with the reopen count (`DispatchState`), blocker detection combining GraphQL native `blockedBy` with body-text `Blocked by #NNN` (logical OR), and open-PR claim detection (`OpenPRClaimedIssues`). |
| `internal/github/pr_snapshot.go` | One consistent read of a pull request through `gh pr view` (`Client.FetchPRSnapshot`, with identity URL check, Draft and label completeness evidence, milestone, head SHA, mergeability and merge state), `Client.DraftPR` (`gh pr ready --undo`) and `ParsePRURL` for `github.com` pull request URLs (`pr_url.go`). Package-level `FetchPRSnapshot` and `DraftPR` run on the production `gh` runner. Delivery and runner call them directly, so no PR snapshot code remains in `internal/runner`. |
| `internal/github/pr_identity.go` | Verified identity of a coder-supplied PR (`Client.VerifyPR`, `PRExpectation`, `PRInfo`) through one `gh pr view` on the injected runner: URL and repository, branch name (`git.ValidateBranchName`) and expected commit (`git.IsCommitID`) are validated before any call, then number, open state, base `main`, same-repository head, branch, Draft when required and head commit, with the canonical URL falling back to the supplied one. It returns the typed `PRNotOpenError` and `HeadMismatchError`, which delivery matches with `errors.As`. It is distinct from `PRSnapshot` (`pr_snapshot.go`), has no package-level wrapper, and keeps no state, so independent Clients run in parallel. |
| `internal/github/pr_writes.go` | Generic pull request writes on the injected runner: `Client.CommentPR` (`gh pr comment`, then the single read of `pr_comment_reconcile.go` after an error), `Client.ReadyPR` (`gh pr ready`) and labels. `Client.AddPRLabel` lists labels (case-insensitive match), creates a missing label on a best-effort basis without `--force` (a failed lookup still attempts a non-forced create, and any preparation failure is only logged at debug level), runs the caller's guard after that preparation immediately before `gh pr edit --add-label`, and returns a guard error unchanged without attaching. `Client.AddPRLabelIf` is the escalation-colored form (`EscalationLabelColor`). Package-level `CommentPR`, `ReadyPR` and `AddPRLabelIf` run on the production `gh` runner and are what delivery uses. Publication policy, agent label naming and `publishedLabelGuard` stay in `internal/runner`. Clients keep no state, so independent Clients run in parallel. |
| `internal/github/pr_create.go` | Pull request creation and the issue Milestone lookup on the injected runner: `Client.CreatePR` runs one `gh pr create` (`--repo`, `--head`, `--base`, `--title`, `--body`, then optional `--milestone` and `--draft`) for an explicit `CreatePRRequest`, takes the first `http(s)://` output line as the URL, and never retries. A gh failure is `gh pr create: …`; output without a URL is an error quoting the first 200 bytes of it with an ellipsis. `Client.IssueMilestone` reads the trimmed Milestone title through `gh issue view --json milestone`. `Client.ConfirmCreatedPR` (`pr_create_reconcile.go`) makes the one read-only GraphQL lookup that decides whether an uncertain create took effect and returns the candidate URL only on unique, exact, complete evidence (see above). None has a package-level wrapper. Whether to look up, the title, body, branch, base `main`, logging and labels stay in `internal/runner`. Clients keep no state, so independent Clients run in parallel. |
| `internal/github/pr_history.go` | Read-only history evidence for explicit PR resume (`Client.FetchPRHistory`, `PRHistory`, `PRComment`, `PRLabelEvent`, `PRActor`; used by ordinary comment confirmation and by the resume evidence authorizer). One call reads every issue comment (opaque GraphQL node ID only, since `databaseId` is a nullable 32-bit Int that current IDs exceed; author login and type, current body, creation time, edit time) and every label addition and removal (event ID, label, actor login and type, time) of one pull request with bounded GraphQL queries of 100 items per page, then one closing read of identity and counts. Every response must name the same authenticated viewer, the requested repository and pull request, and the caller's expected head (`HeadMismatchError` otherwise); `totalCount` must stay constant and match what was read. The result is all or nothing: missing fields, truncation, a repeated cursor or item, decreasing timestamps, more than 1000 comments or label events, a comment body above 256 KiB or more than 8 MiB of raw nodes per connection (counted as each page arrives, so reading stops at the first page that crosses it), a failed page and cancellation return an error wrapping `ErrIncomplete`, the new `ErrInconsistent`, `HeadMismatchError` or the cause, and a zero `PRHistory`. It never parses comment text or decides eligibility; the tests use a fake `gh`. |
| `internal/github/pr_claim.go` | Read-only exclusive-claim check for explicit PR resume (`Client.VerifyPRIssueClaim`, `PRIssueClaim`, `ClaimContendedError`, `ErrUnverifiedClaim`; used by resume authorization and resumed merge monitoring). For one open PR at a pinned full lowercase head it verifies that exactly one open issue of the same repository is linked and that no other open PR claims it. It uses the claim rules of ordinary discovery, now shared as `openPR.hints` (closing references, closing keywords in the body, `issue-<N>` in the branch name; discovery output is unchanged), but keeps every contender instead of the lowest-numbered one, and rejects what discovery ignores: a closing reference to another repository, hints naming different issues and several issues from one hint. Recovery scans branch names without consuming separators, so adjacent `issue-7-issue-8` names both issues, which discovery's pattern does not. The recovery query is separate from discovery and strict: one repository on every page, a stable `totalCount` that exactly the distinct PRs read must meet, no repeated or surplus cursor, no duplicate closing reference identity, a non-blank branch and a commit head on every node, and later closing-reference pages that repeat the repository, number, URL and head of their PR and add up to its `totalCount`. The whole verification is capped at 50 gh calls, checks cancellation before each, and returns a zero claim with an error wrapping `ErrUnverifiedClaim`, `ErrIncomplete`, `ErrInconsistent`, `PRNotOpenError`, `HeadMismatchError` or the cause. It does not check authorship, Draft state, holds or mergeability; the tests use a fake `gh`. |
| `internal/github/pr_eligibility.go` | Read-only eligibility evidence for explicit PR resume (`Client.FetchPREligibilityEvidence`, `PREligibilityEvidence`, `PRReviewer`, `PRReview`; used by ordinary review checkpoints and resume authorization). One bounded GraphQL call reads the authenticated viewer and the pull request: author (login and account type), state, Draft flag, base and head branch, full lowercase head, fork flag and head repository, mergeability, every label, every pending review request and the latest opinionated review of each reviewer. Labels, review requests and reviews must each be a complete single page of at most 100 items (`totalCount` equals the nodes read and no next page); a missing viewer, author or required field, a response for another pull request, a head that is not a commit, a blank or repeated label, a failed read and cancellation return an error wrapping `ErrIncomplete`, `ErrInconsistent` or the cause, and a zero value. Unsafe values (a fork, a closed or merged PR, a hold label, `CONFLICTING` or `UNKNOWN` mergeability) are returned as evidence for the consumer to name; the read decides nothing, compares no head and parses no comment text. It does not read issue linkage; `VerifyPRIssueClaim` does. The tests use a fake `gh`. |
| `internal/delivery/resume_eligibility.go` | Policy of that evidence for explicit PR resume (`CheckResumeEligibility`, `ResumeCandidate`, `ResumeEligibility`, `ResumeRefusalCode`; called by resume authorization). It returns every refusal in a fixed order with a stable code and a fixed-wording detail that holds only logins and counts: another repository or PR, not open (closed, merged or unknown), Ready, base other than `main`, fork or unknown head repository, unsafe branch name, moved head (also for the verified claim), author that is not exactly the authenticated account (login and type both present and equal), not exactly one `agent:<provider>` label, a missing, partial or mismatched exclusive issue claim (a `PRIssueClaim` from `VerifyPRIssueClaim`, never re-read; it must name the same repository, PR number, PR URL and branch and carry a full head equal to the observed one), `needs-human-review` (always blocks), `automation-stopped` (always refused here: only a later proof of a technical handoff may authorize it), confirmed conflicts and unknown mergeability as separate codes, any pending review request, a changes-requested review and an unrecognized review state. A branch name, an attribution label or a claim alone never proves ownership. It leaves ordinary discovery, repair and review behavior unchanged. |
| `internal/delivery/legacy_review.go` | Pure, read-only parser of the legacy review and escalation comment pair for explicit PR resume (`ParseLegacyReviewPair`, `LegacyReviewInput`, `LegacyReview`, `LegacyFailure`, `LegacyRefusal`, `LegacyRefusalCode`; used to prove a legacy handoff and recover the original findings). Input is a complete `PRHistory`, the authenticated account (login and type) and the configured round budget. Only comments of exactly that account count; any trusted comment starting `## Automated review` must be unedited and byte-identical to what `formatReviewComment` or the escalation template of the time writes (`escalated to human review` with `needs-human-review` before #143, `automation stopped` with `automation-stopped` since; the parser re-renders its result and compares, one missing final line feed tolerated), at most 64 KiB, UTF-8 without control characters, at most 100 findings, a summary that holds no host marker and a findings count equal to the bullets listed. The trusted automated comments must be reviews of rounds 1..R at distinct full commits with one recorded budget, then exactly one escalation of round R/M as the last of them, with no other comment of the trusted account after the review of round R; the review of round R must name the current head in full. Supported pairs are `fixFailed` after request_changes (a round R+1 must still fit `min(recorded, configured)`) and `readyFailed` after approve. Exhausted rounds, other technical failures, a round repeated after a conflict repair, edited, truncated, spoofed, ambiguous or incomplete evidence are refused with a stable code and fixed-wording detail that never repeats comment text. The result carries the round, recorded and effective budget, reviewer, head, verdict, summary and findings as untrusted data (`runner.ReviewComment`, ready for the existing fix prompt), the label the template announces and both comment IDs; it does not prove that the label was applied or still stands, and it authorizes nothing. |
| `internal/delivery/review_marker.go` | Pure helpers for stable invisible comment markers used by ordinary review and explicit resume (`ReviewMarker`, `MarkReviewBody`, `FindReviewMarker`, `ReviewMarkerKind`, `ErrReviewMarkerAbsent`, `ErrReviewMarkerAmbiguous`, `ErrReviewMarkerContext`; called by `reviewCheckpoint` and `reviewLoop.postComment` to mark and confirm review and escalation comments; the helpers themselves do no I/O, no persistence and post nothing). `ReviewMarker.Key` binds kind (`review` or `escalation`), lower-case repository, PR number, full reviewed commit and round as `df:v1:<kind>:<64 hex digits>`, the SHA-256 of a canonical length-prefixed encoding of that tuple. The fixed shape (at most 81 bytes) means no key is a prefix of another, so round 1 never matches round 10 nor round 2 round 20, and it is a valid `store.ReviewEffect` key for every accepted identity, including the longest repository names and an HTML-hostile `--` in a name. Inputs are bounded as the store and GitHub bound them: a repository `store.RepoDir` and a pull request URL both accept (owner up to 39 characters without a leading or trailing hyphen, name up to 100 without a leading or trailing dot, never `.` or `..`), a PR in 1..`store.MaxReviewPR` and a round in 1..`store.MaxReviewRounds`; anything else is refused. `MarkReviewBody` keeps the visible text, with trailing line feeds reduced to one, and appends a blank line and `<!-- dumb-factory:review-effect <key> -->` as the last line; visible text that is blank, oversized, not UTF-8, holds control characters or contains the namespace, `df:v1:` or the key in any letter case is refused, so reviewer text cannot forge or embed a marker. `FindReviewMarker` takes a verified `github.PRHistory`, the trusted account and the exact marked body, and returns the opaque comment ID only when exactly one comment holds the key (case-insensitively, anywhere) and it is authored by the trusted login and type, byte-equal to the body and never edited, the test `CommentPR` reconciliation uses. No comment holding the key is `ErrReviewMarkerAbsent`, which only says that no marker is visible in the snapshot that was read and never proves that an earlier write did not happen (it may be in flight, not yet visible or deleted), so a caller still needs the pending effect of its private record and a fresh postcondition read before it writes again; any other trace (duplicate, edit, other author or type, differing body, quote, embedded or mixed-case marker) is `ErrReviewMarkerAmbiguous`; another repository, PR, URL, viewer, a head that is not a full commit, a comment without an ID, an invalid marker or an unmarked body is `ErrReviewMarkerContext` before any comment is read. The history head need not equal the reviewed commit. Errors never repeat comment text or authors. A marked comment is not a legacy record: `ParseLegacyReviewPair` compares bodies byte for byte and refuses one. The visible review format and `Client.CommentPR` are unchanged. |
| `internal/delivery/handoff_proof.go` | Pure policy that proves an active hold label is the factory's automatic technical handoff, for explicit PR resume (`ProveTechnicalHandoff`, `HandoffInput`, `HandoffProof`, `HandoffRefusal`, `HandoffRefusalCode`; used by resume decision and revalidation). It needs one coherent snapshot (the `ResumeCandidate` evidence and a complete `PRHistory` for the same repository, PR and full head, read by the authenticated account), exactly one hold label that the escalation announces (legacy pre-#143 comments announce `needs-human-review`, the current template and every record `automation-stopped`; the other hold label must be absent) and a technical escalation from one of two separate sources. Without a record: the exact legacy pair of `ParseLegacyReviewPair`. With a record: a covered one (`ReconciliationCandidate`) for the same repository, PR, branch, head and, when the verified claim is present, issue, with a technical escalation of a known reason, no pending push or Ready, the escalation comment found by its exact marker (`FindReviewMarker`) and confirmed in the record with that very comment ID (a deleted and identically reposted comment has another ID), plus the `automation-stopped` label effect for the same round and head, which must be confirmed (a covered run saves the intent before the attach and confirms it after; a missing, pending, absent or unknown effect is refused, because a crash before the attach followed by a person's label from the same account looks like a lost success); a record that fails never falls back to comments. The history must hold exactly one hold label event, the addition by the authenticated account, strictly after the escalation comment (separate lists: equal seconds are refused) and within ten minutes (a conservative guard, not proof). Every comment needs a unique ID and a creation time, as does the label event, in both sources. No other comment may be created at or after the escalation, and no earlier comment may have been edited at, after or at an unknown time relative to it. Evidence limits: the factory usually shares its account with the operator, so same-account labels in the same position are indistinguishable without a record; a lost attach response is refused for the same reason, as pending; history holds no commits, reviews, PR body or Draft state (head equality and `CheckResumeEligibility` cover them); a record is a claim, and refusing extra comments or hold events costs coverage on purpose. `CheckResumeEligibility` keeps refusing both labels. |
| `internal/delivery/resume_decision.go` | Pure decision of the next step of an interrupted review for explicit PR resume (`DecideResume`, `ResumeInput`, `ResumeDecision`, `ResumeAction`; refusals are `*ResumeRefusal` with the codes of `CheckResumeEligibility` plus `evidence`, `handoff`, `record`, `rounds`, `unsettled`, `foreign` and `no-step`; called by the resume evidence authorizer). It keeps every gate of `CheckResumeEligibility` and lifts only the refusal of the one hold label that `ProveTechnicalHandoff` proves, and it needs a coherent history (`handoffContext`). The load result of the record selects the source: only `ErrReviewRecordMissing` permits the legacy comment pair (which needs the proven handoff label); a readable record is the only source then, never falls back to comments, and an uncovered or lapsed one refuses; any other load error, a corrupt record included, refuses; a record that escalated needs its label proven and a hold label without a record escalation is refused. From a record the step follows the design table: review the same head and round, publish the stored review once, run the fix (the review of the fix is the next round), push the retained fix commit, review the landed fix as the next round, or promote. The record is compared with fresh reads, never trusted: the review comment is found by its exact marker, once, unedited, of the account and with the recorded ID (found once, the comment is posted whether the record confirmed it, holds it pending or never named it, unless another comment also shows a review of the head, such as a later verdict, another marker or a plain or stripped copy; a pending comment or Ready write is an unknown outcome and refuses, since the original may be in flight or a person may have made the pull request a Draft again, so only an intent the record proves absent, with a history that holds no copy without its marker and no edited comment of the account and no review comment of the account for another head (the absent comment has no time to order it by, and a round number or marker does not bind a comment to the record, so reviews of earlier rounds refuse too; the one exception is the review of the record's own round for an earlier head that the record holds as a confirmed comment effect, exact marker and comment ID, followed by a confirmed chain of conflict repair pushes to the record's head), is published again; the review writer proves a review comment absent only when the run stopped after saving the intent and before making the call. A made call alone never proves absence, whatever it returned: its intent stays pending and refuses, unless the fresh history holds exactly one unedited comment of the account with the exact marker of that effect, which confirms the publication and lets the review go on (fix or promotion). A crash, a failed save or an absent marker after a made call still refuses); the recorded fix and conflict repair pushes must form one chain of commits that leads to the remote head, a head outside it or behind the record is foreign, a confirmed push the remote lacks is foreign, and only an undispatched resumed fix can be sent at the reviewed head (a pending push requires positive readback); a head that only recorded repairs advanced makes the verdict stale and reviews the same round again; a hold label proven at the escalation head stays valid when the remote head moved only by the recorded push chain (the proof is repeated at the escalation head on the same fresh history and label event, never for any other move; `ProveTechnicalHandoff` itself stays fail closed); a review of a head the history already shows reviewed refuses as a stale record; a review comment of the account that is not older than the found one (any head, equal seconds included, so ordering is ambiguous) supersedes it, while older reviews of other heads are history; an escalation comment of the account for the record's round that the record does not name (its saves failed, so it holds no escalation and no label may exist either) refuses instead of reusing the stale verdict or approval. The legacy source resumes only a fix: a legacy Ready failure is refused as no step, because `PRHistory` holds no ready-for-review or convert-to-draft events and a person's Ready followed by a Draft again looks the same. The budget is the lower of the recorded and the configured maximum: a review needs its own round, a fix or its push needs a round after it, promotion and publication need none, and `RecordedMax` keeps the budget the stored comment names. The decision carries the stored verdict as untrusted data and the `HandoffProof`. For one next round after a bound resumed fix, it re-proves the original escalation, review and label from the evidence kept by the checkpoint and fresh history. |
| `internal/store/review_records.go` | Durable per-PR review checkpoints for explicit PR resume (`ReviewRecord`, `ReviewRecords`, `RepoLock.ReviewRecords`; `main` opens it under the held lock when a reviewer is configured and passes it through `delivery.Options.ReviewRecords`; ordinary review and explicit resume read and update checkpoints under repository ownership). `Interim` records may hold comment, push, Ready and label effects (a Ready effect needs the `approved` phase, a label effect names its label) and never authorize a replay. `Coverage` is the writer's opt-in claim (`intents-v1`: every external write had its intent saved first, `lapsed`: it stopped recording, none: unknown) that makes a record a `ReconciliationCandidate`; it only lapses, an unknown value is corrupt, and absence is never evidence even in a candidate. `Escalation` keeps the fixed reason and kind (`technical` or `handoff`) of a stop apart from any label. Versioned, bounded, private JSON files in `<state>/dumb-factory/<owner>/<repo>/review-records/`, apart from telemetry and outside worktrees. Every operation runs under the held `RepoLock`: `Release` waits for running operations and later calls fail with `ErrRepoNotOwned`. Saves replace atomically against the stored revision. Corrupt, unknown-version, foreign, symlinked, swapped-directory or oversized data fails closed and is never overwritten. Only `Retire` with a confirmed Ready, merged or closed outcome removes a record. Lifetime and bounds: [Operations Reference](./operations.md#review-records). |
| `internal/delivery/review_checkpoint.go` | Interim durable checkpoints of the ordinary issue `reviewLoop` (`reviewCheckpoint`, `newReviewCheckpoint`; set only by `issueWorker.process`, so the conflict re-review and idle reconciler write nothing). It records the verified round start before the reviewer, the validated verdict (reviewer provider and model, summary, findings) after the head checks and before the comment, and retires the record it created on a confirmed Ready or an observed merge or closure. `fixStarted` saves the fix start before the Developer, and `pushIntent` and `pushed` save the verified local fix commit as a pending push effect before `git push` (`reviewLoop.pushIntent` reads the local checkout once) and confirm it only after the exact success, pinning the push through `PushBranch`'s `expectedHead`; a push that `PushBranch` itself reconciled by its exact remote read confirms as a success, while an error it still returns (even if the push landed), another commit or a canceled push leaves it pending and stops recording. `repairHook` does the same for the conflict repair pushes of `reviewLoop.gateConflicts`: it is installed on the shared `conflictRepairer.onPush` only for the length of that gate, `pushResolution` calls it after admitting the published head and before the already pinned push, and the effect `repair:<head>:<repaired head>` leaves the phase, verdict and head untouched, so an old approval never covers the new head (`tip` chains several repairs; a repair before the first round creates the record). With `commentReads` (set by `issueWorker.process` from `FetchPREligibilityEvidence` and `FetchPRHistory`) it also saves the intent of each review and escalation comment as a pending effect before `reviewLoop.postComment` posts it with a `ReviewMarker`, and confirms it with the comment ID after one verified read under one child deadline (`hostcmd.DefaultTimeout`) and `FindReviewMarker`; anything unproven leaves the intent pending and stops recording. `approvalIntent` saves the approved phase and a pending `ready:<head>` effect right before the one Ready write, `readyConfirmed` confirms it after the success or the existing lost-response reconciliation read (`reconcileReady` calls `readyUnproven` before it escalates), and the escalation guard in `reviewLoop.escalate` saves a pending `label:<head>:automation-stopped` effect (`labelIntent`) right before the one attach and confirms it (`labelAttached`); a confirmed label proves neither ownership nor a right to remove it. Anything unproven stays pending and stops recording. Records are `Interim`: no resume, so they are never replayed automatically. With comment reads each record names `intents-v1` coverage, a candidate for later reconciliation, and `stop` lapses it (`lapse`) when the run goes on with a write it cannot record: an unproven write, a failed save, or a comment or label for a round or head the record does not hold (a shutdown or pause does not lapse). `escalationIntent` records the reason of a stop (`escalationKind`: technical failures, everything else and every unknown reason a handoff) in the save of the escalation comment intent, or alone without comment reads. The URL repository must equal the records' repository (case-insensitive). An existing record of the PR is never overwritten or retired, a record that changed is never retired, and the first persistence failure logs one fixed-text warning (no record content, no raw error) and disables the rest of that run; the review outcome never changes. Limits: [Operations Reference](./operations.md#review-records). |
| `internal/github/lifecycle.go` | `release/*` Milestone listing and closing, Milestone issue listing, Feature child-task extraction (checklist, `Part of #F`, sub-issues) and closing with a comment, OpenSpec change extraction, and open archive PR lookup (`spec/archive-milestone-<M>`). |
| `internal/runner/coder.go` | `Coder` interface, `SubprocessCoder` with write-capable headless adapters for `claude`, `antigravity` (`agy`), and `codex`, timeout, heartbeats, optional `--model`/`--effort`, optional stderr suppression, validated JSON envelope unwrapping (`structured_output`, `result`, presence-aware turn, token and cost metrics), optional `OnProgress` streaming progress, and per-run transcript logs. |
| `internal/runner/reviewer.go` | `Reviewer` interface, `ReviewResult`/`ReviewComment`, `ParseReviewOutput`, and `SubprocessReviewer` with read-only headless adapters for `claude`, `antigravity` (`agy`), and `codex`. |

### Dependency direction

`internal/delivery` holds the Issue and archive delivery code and `internal/release` holds the Feature and Milestone reconciliation policy. The rules below apply to both packages:

```mermaid
flowchart TD
    Main["main (composition root)"]
    Factory["internal/factory"]
    Delivery["internal/delivery"]
    Release["internal/release"]
    Infra["internal/config · github · git · runner · store · scheduling"]

    Main --> Factory
    Main --> Delivery
    Main --> Release
    Factory --> Infra
    Delivery --> Infra
    Release --> Delivery
    Release --> Infra
```

- `internal/runner` holds only agent operations (coders, reviewers, harnesses, streams, quota and pause coordination). Its production files import `internal/config` and `internal/hostcmd` and never `internal/git`, `internal/github`, `internal/delivery` or the scheduler and release code; `TestDependencyDirection` in the package enforces this. Publication verification, pushes, PR creation, attribution labels and PR comment text live in `internal/delivery`.
- `internal/factory` knows nothing about delivery or release. The root injects the worker (`factory.WorkFunc`), the idle steps (`func(context.Context) factory.IdleResult`) and the quota gate (`factory.Gate`).
- Neither `internal/delivery` nor `internal/release` imports `internal/factory`, and delivery imports no release code. Release imports delivery and reuses its archive operations: the root hands `*delivery.Delivery` to `release.New`, whose `Reconciler` calls `Delivery.RunArchive` and `Delivery.WaitArchiveMerge`. The root adapts delivery and release outcomes to `factory.WorkResult` and `factory.IdleResult` in `delivery_wiring.go` and `release_wiring.go`, and hands `*delivery.Delivery` to the scheduler as its `factory.Gate`.
- The root creates the telemetry writer and the dashboard feed and passes delivery only a `delivery.Telemetry` recorder; delivery never opens the state store or serves a dashboard.
- No package imports `main`. Slot ownership, cooldowns and the `--once` batch stay in `internal/factory`; the other packages never touch slots.
- The root keeps the CLI, configuration, final user output, exit-code mapping and every concrete constructor.

---

## What `dumb-factory` Requires

### From the Local Environment

- **Pre-cloned target repository:** `dumb-factory` must be launched inside a local git clone (`git rev-parse --show-toplevel` determines the repository whose `.git` is shared by the worktrees). The primary checkout is not modified.
- **Authenticated CLIs on `PATH`:**
  - `git` (with `git worktree` support) configured with push access to `origin`.
  - `gh` authenticated with a token that can read/write **Issues**, **Pull requests**, and **Contents**.
  - The configured **headless coder harness** (`claude`, `agy`, or `codex`) already authenticated and capable of non-interactive execution.
  - Only with `reviewer`: the reviewer harness (`claude`, `agy`, or `codex`) authenticated for headless use.
- **Verification toolchain:** whatever tools the repository's `AGENTS.md` / `workflow_skill` require (for this repo: Go, `gofmt`, `golangci-lint v2.16.0`).
- **Writable paths:** `~/.config/dumb-factory/config.json`, `log_dir` (default `~/.local/state/dumb-factory/logs`), and the user cache directory for the runtime directory.

### From GitHub & the Target Repository

- **Issue hierarchy:** Milestones (`release/X.Y.Z`) -> parent Feature issues (`type:feature`, never picked as work) -> atomic Task/Bug issues (`type:task`, `type:bug`). For Feature auto-close, link children via a Feature body checklist (`- [ ] #N`), `Part of #F` in the child body, or native sub-issues.
- **Review skill (only with `reviewer`):** `reviewer.skill` (default `.agents/skills/review-pr/SKILL.md`) in the primary checkout, defining the review rubric and the `{ verdict, summary, comments }` output contract.
- **Archive skill (only with `auto_archive_openspec`):** `archive_skill` (default `.agents/skills/archive-milestone/SKILL.md`) in the primary checkout, and Milestone descriptions or Feature bodies that reference `openspec/changes/<name>`.
- **Explicit readiness gate (recommended):** setting `issue_label: "agent:ready"` prevents `dumb-factory` from picking draft issues before they are reviewed.
- **Dependencies:** expressed via GitHub's native **Blocked by** sidebar relationship and/or `Blocked by #NNN` lines in the issue body. With several slots, use them for tasks that touch the same files to avoid conflicting PRs.
- **Explicit workflow skill file:** a markdown skill file at `workflow_skill` (e.g. `.agents/skills/implement-issue/SKILL.md`, formatted per the [Agent Skills Specification](https://agentskills.io/specification)) describing repo rules, verification checks, branching from `origin/main` (never `git checkout main` inside a worktree), PR conventions (`Closes #NNN`, Milestone), and the required JSON output contract.
- **Specifications (optional, recommended):** OpenSpec (`openspec/config.yaml`, `openspec/specs/`, `openspec/changes/`) referenced from Milestone descriptions and the `OpenSpec Reference` field in Feature/Task issues.

### Provider Quota Pause

`internal/runner` classifies a verified harness usage limit as a `QuotaError` before generic exit and parse handling (`quota.go`; the Claude envelope has `is_error=true` with a success subtype). `runner.PauseCoordinator` (`pause.go`) keeps one in-memory pause per canonical provider, shared by all slots and roles. The `providerGate` in `internal/delivery/quota_pause.go` applies it to the workflow:

- **One deadline, one probe.** The pause lasts until the later valid reset (or a 5 minute to 1 hour exponential backoff when it is unknown). At expiry exactly one caller is admitted as a recovery probe. A quota failure extends the pause, a success lifts it, and results of older generations cannot lift a newer pause. The lock is never held while waiting, running a subprocess or notifying observers.
- **Roles.** Implementation waits outside the subprocess timeout, keeping the slot, claim and worktree, and revalidates the issue before resuming with a continuation prompt. Review, fix, conflict repair and archive calls are skipped during a pause and the caller waits (`waitAvailable`) and repeats only the interrupted call, without consuming review rounds or repair budget. Dispatch and idle reconciliation sleep until the next deadline or a pause change, while PR merge monitoring continues.
- **`--once`.** The gate never waits. The first verified failure marks the provider exhausted for the batch and the final summary reports it with exit code 1.
- **Events.** The coordinator emits `paused`, `deadline_extended`, `probe` and `recovered` once per transition, outside its lock, as a log line and to an optional `PauseObserver`. Events carry the UTC time, provider, role, reason category and the next-attempt and reset times, never harness output, prompts or paths. A lost notification cannot change scheduling.
- **Verification.** `quota_recovery_test.go` runs two slots with fake `claude` executables and a controllable clock through all five roles, one failed and one successful probe, shutdown during a pause and the absence of sensitive text in events and logs.

Pauses are process-local, so a restart forgets the timer. The provider key is shared by every model of a provider and may pause a model with a separate quota.

---

## Constraints & Current Limitations

- **Headless LLM harnesses only:** `SubprocessCoder` invokes the coder in non-interactive batch mode using the adapters in [Coder Harness Adapters](#coder-harness-adapters). Harnesses that require an interactive TTY, browser prompts, or manual tool approvals will hang or fail.
- **Supported providers only:** coder and reviewer each support `claude`, `antigravity` (`agy`), and `codex`. Another harness needs a new adapter or a custom `runner.Coder` implementation.
- **Attribution depends on the coder:** the host applies the `agent:<provider>` PR label, but the `Co-Authored-By` trailer is written by the coder following the workflow skill, so a harness that ignores the skill leaves commits without it.
- **Slots stay busy until merge:** a slot is held from worktree creation until its PR is merged or closed (or review is escalated), so throughput is bounded by review speed. Parallel PRs branch from the same `origin/main` and can conflict; the host routes confirmed conflicts back to the coder (bounded), but keep `slots` small (2–3) and use `Blocked by` for overlapping tasks.
- **Human-in-the-loop merge:** `dumb-factory` never merges PRs or enables auto-merge. The optional automated reviewer only gates when a Draft PR is marked ready; each worker then monitors the PR (state, head and mergeability) until a human (or external merge flow) merges or closes it, repairing conflicts with main as described in [Conflict Recovery](#conflict-recovery-during-publication-and-merge-waiting). Escalated Draft PRs (`automation-stopped`) need a human to finish them.
- **Review cost:** each review round runs a reviewer (up to `ReviewerTimeout`, 15 minutes) and, on `request_changes`, another coder run, so `max_rounds` bounds the extra time and cost per issue.
- **Archive PR wait blocks dispatch:** the lifecycle reconciler runs in the coordinator goroutine, so while it waits for an archive PR to merge no new issues are dispatched. This is normally harmless because an eligible Milestone has no open issues left.
- **One repository per process:** each process targets one `repo` from its config file; running multiple repositories requires separate processes with `--config <path>`. Their runtime directories are isolated automatically.
- **Operational bounds:** open issues and open PRs are fetched page by page (100 per page, at most 100 pages) on each poll; each coder run is capped at `CoderTimeout` (30 minutes); each occupied slot polls `gh pr view` every `poll_interval`.
- **Hard kills leave files behind:** after `SIGKILL` or power loss the run directory stays in the cache directory until removed manually (stale worktree metadata is pruned on the next start).
- **Zero external Go dependencies:** the codebase strictly uses the Go standard library (`go.mod` has no `require` dependencies) and must cross-compile for Linux, macOS, and Windows.

---

## Planned Extension Points (v2)

Planned evolutions not yet implemented:

1. **Pluggable `Coder` implementations** (`internal/runner/coder.go`): beyond the built-in `claude`, `agy` and `codex` adapters, plug in direct API runners via the `Coder` interface without changing the coordinator or workers.
2. **Progress telemetry** (`<runtime dir>/progress/`): a sibling of `worktrees/` reserved for per-slot progress files in a future change.
