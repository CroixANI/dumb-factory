# Agent runtime direction

The factory supports headless agents and per-role Antigravity ACP sessions. See [architecture](architecture.md) for the delivery lifecycle and the [roadmap](roadmap.md) for release order.

## Ownership

| Question | Authority |
| --- | --- |
| Which task, role and revision are running? | The factory owns the issue claim, logical stage, review round, checkout and verified Git identities. |
| How does the agent receive work? | The role's adapter controls configuration, permissions, session, prompts, cancellation and shutdown. |
| How does a result arrive? | A configured result channel provides a typed candidate. The host checks completion, schema and current revision before acting. |
| How much did it cost? | The existing telemetry writer consumes normalized observations with source and coverage. |
| Can a change merge? | Existing host checks and human merge authority remain in force. |

## ACP coder turns

One issue worker owns at most one live coder session. It launches the trusted Antigravity CLI in the verified worktree with its sandbox enabled, negotiates ACP version 1 and confirms `accept-edits`, model and effort before prompting. The factory checks permission callbacks. Native operations performed inside the harness depend on the installed harness and its sandbox.

| Permission request | Decision during an active coder turn |
| --- | --- |
| Read or write a file | Allow once for a recognized read or edit tool targeting one unambiguous worktree path. An existing target must be a regular, single-link file. A write can create a file. |
| Traverse a symlink, escape the checkout, or access Git metadata or protected files | Deny, including `.git`, `.ssh`, `.env*`, `*.pem` and `*.key` components. |
| Run a command, request a persistent grant or use another session's authority | Deny. A permission failure stops the turn. |
| Call `submit_result` | Allow one submission bound to this turn's attempt ID. The host requires a matching validated result, completed tool call and successful `end_turn`. |

At turn end the edit grant expires and the host removes the attempt state. A missing, duplicate, stale or invalid result, or a failure after submission, blocks the commit. For a successful edit result the host verifies the branch, base head, index and exact file list before committing. Delivery owns the push, PR, comments and Ready transition.

During review the coder stays idle with no active edit grant. A fix needs the same run, issue, worktree, branch, expected clean head and settings, plus readback of the reviewed head and exact unedited comment. A matching session receives a fresh attempt ID. If the identity changes, delivery closes the session. It also closes the session before merge monitoring, worktree release or slot reuse. [Recovery after interruption](operations.md#acp-coder-recovery-and-rollback)

## Verified ACP inspection

The installed Antigravity harness enforces its sandbox, uses the operator's login and can perform native reads without asking the factory. Use ACP with a trusted harness and checkout. Post-run Git checks can detect a dirty worktree or moved revision. External reads and transient side effects remain under harness control. Before sending the assignment, the factory confirms plan mode and the requested model and effort. It binds each permission decision to the session, request ID, tool identity, arguments and working directory.

| Requested operation | Factory decision |
| --- | --- |
| Read an allowlisted regular file in the checkout | Allow once after checking the literal path and excluding symlink traversal. |
| Inspect local Git state | Allow once for the exact supported forms of `status`, `ls-files`, pinned `log`, `show` and `diff`. The diff commands disable pagers, external diff helpers and text conversion. |
| Submit the verdict | Allow once for the current attempt's MCP server and validated `submit_review` arguments. |
| Write, use the network, read an external path, chain commands or request only a persistent grant | Reject or cancel the request and stop the attempt. |

For approval the host matches completed tool output against each full per-file text diff from merge base to head, including deletions, and the complete blobs at head for `AGENTS.md`, `openspec/config.yaml` and the referenced OpenSpec documents. Status, diff statistics, samples, truncated output and native reads without callbacks earn no inspection credit. A binary summary or mode-only diff cannot prove text coverage. An actionable `request_changes` can still be accepted with partial coverage. ACP frames are bounded to 1 MiB and the session to 30 minutes. A small assignment can still consume substantial model context. [Native qualification and usage](agy-acp-native-review.md)

## Migration

1. **Review first.** [Antigravity ACP](../openspec/changes/archive/2026-12-22-antigravity-acp/proposal.md) lets the agent inspect a pinned checkout on demand. [Per-attempt MCP](../openspec/changes/archive/2026-12-22-ephemeral-stdio-mcp/proposal.md) delivers the verdict. A larger pipe alone cannot guarantee complete review.
2. **Issue coding.** Antigravity supports scoped edit turns and verified continuation across fixes. The offline CLI fixture exercises an independent headless reviewer, restart during a fix and failure after submission. [CLI fixture](../acp_coder_e2e_test.go) · [Installed harness qualification procedure](operations.md#qualify-an-installed-acp-coder)
3. **Second protocol.** Use Codex App Server over stdio. Compare its turn, item, interrupt and usage semantics with ACP before extracting a common interface. Require an adapter compatibility test for each supported version. [Offline Codex fixtures](#offline-codex-app-server-fixtures)
4. **Claude.** Test session hooks and scoped MCP in trusted worktrees. Require reliable unattended prompts, cancellation, permissions and completion without terminal scraping or a required shared daemon. Keep the existing transport if these conditions fail.

Roll out per role. Unsupported combinations fail before dispatch. Allow an explicit operator rollback for future runs. Never replay a failed paid invocation on a different transport automatically. Keep transient state private to the attempt, independent of slot and checkout reuse.

## Offline Codex App Server fixtures

A Codex reviewer can [opt in to App Server](tool-setup.md#opt-in-codex-app-server-review). App Server coding is planned. Tests use an offline peer in [`internal/testcmd/codexpeer`](../internal/testcmd/codexpeer) in place of the Codex CLI. For each CLI version, `testdata/<version>/exchange.jsonl` holds a synthetic exchange: initialization, an ephemeral thread, the MCP inventory, one tool call, token usage and the terminal turn event. The peer answers `--version` with `codex-cli <version>` and accepts only `app-server`. It writes the server frames in order and exits with status 1 when a client frame differs from the fixture.

`testdata/<version>/contract.json` lists the required fields of each frame according to the CLI schema. `go test ./internal/testcmd/codexpeer` checks the fixture against this file without the CLI. It also sends the fixture's `submit_review` arguments to the factory's MCP server and requires the same input schema and acknowledgement as the fixture.

To check the fixture against an installed CLI, run `CODEX_APP_SERVER_CLI=codex go test -run TestFixtureMatchesInstalledSchema ./internal/testcmd/codexpeer`. The test requires the fixture version from `codex --version`. It runs `codex app-server generate-json-schema` in a temporary directory and starts no thread or turn, so it makes no model call. It fails on undeclared methods or fields, type and enum mismatches and a stale `contract.json`. Add `CODEX_APP_SERVER_UPDATE=1` to rewrite `contract.json`. For a new CLI version, copy the fixture directory to the new version, update the version constant in the package and edit the frames until the check passes. Keep paths, IDs, prompts and user agents synthetic.

To run one turn through an installed CLI, run `CODEX_APP_SERVER_CLI=codex go test -run TestInstalledCodex ./internal/runner/codex`. The test uses a temporary `CODEX_HOME` and a local synthetic model provider, so it makes no model call and needs no sign-in. It requires a verified `submit_review` result and a clean server exit. Run it for each new CLI version.

## Measurements from the first adapter

For an ACP review, the run history records the logical round and a separate attempt with the effective settings, instruction digest, session and turn IDs when available, prompt size, permission counts and failure phase. Use those fields to diagnose a stopped review. The headless transcript format applies only to headless invocations. ACP keeps raw protocol frames and tool arguments out of shared history.

Join repository, issue, PR head, run, stage, role, logical round and attempt to session and turn when known. A session can span attempts. A turn can contain several model requests. Record transport, harness version, effective model and effort, procedure digest, timing, outcome, retries and failure phase. Distinguish the supplied procedure from observed skill loading.

Keep input, output, cache, reasoning and reported cost separately with provider semantics. Derive deltas from cumulative counters only with a known baseline. Do not sum parent and child totals or count context occupancy as spend. Keep tariff estimates separate from reported cost. Report coverage alongside aggregates. Do not copy prompts, patches or tool arguments into shared metrics.

For delivery reports, retain claim, verified AI approval, Ready, human review and merge timestamps separately. Invalidate stale approval after a push. Report quota waits separately and label Ready-to-merge as elapsed wait, which may include CI. Later link issues to features and releases, confirmed regressions and observation windows. Compare versions on the same fixtures before attributing cost or quality differences to a skill.
