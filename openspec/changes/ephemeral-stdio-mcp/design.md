# Design

## Context

At `618250c`, main.go parses flags, installs a stdout logger and acquires repository ownership before polling. The worker keeps one checkout through coding, fixes and merge monitoring. The runner already executes argv directly, bounds capture and streams both pipes to private logs. Claude and agy can still return a nested JSON string that the runner searches for a payload. Codex normally writes its own output file.

The proposed process tree has two independent streams.

```text
factory (poller, lock, worktree, GitHub)
  └─ CLI (existing login, print mode)
       ├─ stdout / stderr → host progress, status, usage and transcript
       └─ dumb-factory mcp --issue 7 (CLI owns both stdio pipes)
            └─ submit_result → <worktree>/.dumb-factory-result.json
```

## Goals / Non-Goals

Keep unattended operation and make the result independent of assistant formatting. A CLI login remains a prerequisite. No TTY emulation, provider SDK, API key, OAuth setup, global MCP registration, network listener, daemon or automatic provider switch. Defer optional `report_progress` because streaming already supplies progress. Reviewers retain the read-only verdict protocol. Archive runs have no issue identity and keep their current protocol.

## Decisions

### 1. Small protocol surface in the existing binary

Dispatch the exact first argument `mcp` before poller flag parsing, setup, logging, repository locking or pruning. Use an isolated flag set writing help and errors to stderr. Require a positive issue number and host-provided absolute worktree, repository, run and invocation identifiers. Never use a default working directory when context is missing.

Implement a narrow Go stdlib server with injectable reader, writer and diagnostics. The official ModelContextProtocol NuGet package targets .NET and would require another runtime or a rewrite. A Go SDK would violate the project's zero-module rule. Hand-written support is feasible for one synchronous tool but requires explicit interoperability tests and revision maintenance.

Follow MCP [stdio framing](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports), [lifecycle](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle) and [tools](https://modelcontextprotocol.io/specification/2025-11-25/server/tools). Start with revision 2025-11-25. Negotiate only tested versions, returning a supported revision when the requested one is unknown. Require client initialization before tool access. Advertise only tools, give server identity, accept ping and ignore unknown notifications. Preserve string and integer IDs without floating-point conversion. Flush one compact UTF-8 object per newline. Send no reply to notifications and never execute a notification as a tool call. Use JSON-RPC errors for parse, invalid request, method and parameter errors. Report tool execution failures via `isError` without exposing raw input.

Bound each request to 1 MiB. Reject duplicate keys, trailing JSON and non-object messages. End the session safely on oversized frames, broken pipes, cancellation or EOF. Keep usage text, diagnostics and panic handling off stdout. Test the actual binary with concurrent stderr draining.

### 2. Result contract and trust

Generate the advertised input schema and both validators from the same domain contract. Require `status` (success or failed), `prUrl` (string or null) and a nonblank `summary`. Allow nullable strings `branch`, `prTitle` and `prBody`. Reject extra fields. Keep cost, turns, duration and transcript paths host-owned. A blocker maps to failed plus a reason. The issue skill should normally submit null prUrl for host publication. A supplied URL still requires the existing identity checks.

Serialize a versioned envelope containing repository, issue, run ID, attempt ID and payload. The child obtains identity from its launch context, never tool arguments. Use a private same-directory temporary file, finish and close it, then publish exclusively without overwriting an existing destination (for example via a hard link followed by removal of the temporary name). Fail safely on unsupported filesystems. Acknowledge only after publication. Reject duplicate submissions even across competing children. Enforce a bounded read and repeat validation in the host.

The worktree is writable by the coder. A matching ID alone cannot prove a tool call. Before acknowledging the tool call, have the child record a receipt containing the invocation ID and SHA-256 of the exact published bytes in a private, host-reserved attempt directory outside the checkout. Pass its location in the server configuration, never in tool arguments. Create it exclusively and remove it during invocation cleanup. Require a matching receipt and file after the CLI exits. A crash between writes fails closed. This avoids depending on provider-specific tool-event echoes. Verify that sandboxed MCP children can access this directory without relaxing permissions before enabling an adapter. This guards against accidental direct writes and stale data. It does not authenticate hostile processes running as the same OS user. Preserve host checks of clean checkout, branch, remote, PR, SHA and mergeability.

### 3. Lifetime and path ownership

Keep repository locking in the poller. Allocate a fresh `df-<issue>-<random-run-id>` worktree under the existing runtime root with at least 128 random bits from crypto/rand. Track the returned path through deferred cleanup, including prepare failures. Preserve worktree-manager serialization. Existing published repair checkouts retain their branch ownership checks and get fresh per-invocation state.

Generate a new random attempt ID for each coder invocation, including fixes and retries. Reserve private configuration outside the checkout for Claude. For agy use its fixed workspace filename inside the unique checkout. Pass `DUMB_FACTORY_WORKTREE` and identity fields through the server entry's env map. No process-wide environment mutation. Use the absolute running binary path and separate argv elements. Never serialize credentials or inherited environment dumps.

Reject tracked, pre-existing, linked or redirected reserved paths, including unsafe .agents parents and Windows reparse points. Use root-confined file operations and no-follow checks on the actual handles. Resolve the project's Go 1.21 compatibility constraint before relying on newer stdlib APIs. Fail closed where safe confinement is unavailable. Do not modify shared Git excludes. Teach the skill to ignore only the exact host-owned workspace config during work, stage explicit paths and submit after committing. Check index and every outgoing commit for reserved artifacts, including files added and later deleted. A contaminated commit blocks push even if the final tree is clean.

Register cleanup immediately at each allocation. Stop and reap the invocation and its MCP child before consuming the result. Use bounded cancellation, account for descendants retaining pipes and prevent late writes. Remove owned files and only newly created empty directories before ordinary checkout verification. A cleanup error blocks publication. Keep the worktree across review and nonterminal waits. At terminal completion use the manager's bounded independent cleanup context for forced worktree removal and pruning. Abrupt process death can leave private files. Never adopt a leftover result or remove another run's files.

### 4. Provider integration

Extend the existing invocation builder with a scoped preparation step returning argv additions, child settings, an event decoder and cleanup. Select by role and canonical provider before spawn. Keep Go exec.CommandContext, separate stdin, concurrent bounded stdout/stderr sinks, timeouts, transcript redaction and cancellation. The harness is the MCP client. The host never writes JSON-RPC into the prompt stream.

- [Claude Code](https://code.claude.com/docs/en/cli-reference) uses `-p --output-format stream-json --verbose --mcp-config <private-file> --strict-mcp-config`. Use a unique server name and allow only its exact qualified submission tool alongside existing permissions. Preserve model, effort and turn limit. Remove the competing final-answer schema for MCP calls.
- [Antigravity](https://antigravity.google/docs/mcp/) reads `.agents/mcp_config.json` in the workspace alongside global and plugin definitions. Workspace scoping protects the user's files but does not guarantee Claude-style isolation. Use a unique server name, `--mode accept-edits --sandbox --input-format stream-json --output-format stream-json -p=` and one encoded user turn on stdin. Verify tool availability, any approval requirements and denial events under ordinary print-mode permissions. Never bypass approvals or invoke global setup.
- Both generate JSON with an `mcpServers` map containing a command, argument vector and scoped env. Unavailable login, discovery or permission yields an actionable local failure. Never retry with wider permissions. Codex keeps its existing adapter. Future Codex and Gemini MCP adapters must demonstrate equivalent isolation before registration.

### 5. Outcome precedence

1. Cancellation or timeout stops execution and discards any result.
2. Check failed provider events and bounded provider-specific stderr diagnostics before generic exit or missing-result errors. [agy print-mode documentation](https://antigravity.google/docs/cli/headless/) describes nonzero failures without promising that code 3 uniquely indicates quota. Treat 3 as a candidate. Require a verified quota signal, or a tested version-specific mapping, before pausing. Ignore quoted model text and GitHub throttling.
3. Delegate verified limits to the shared provider coordinator. Retain the logical round and worktree in continuous mode, discard transient artifacts, recheck ownership and resume only the interrupted call. Under `--once` fail without waiting. Never hot-loop.
4. Any other nonzero exit, failed or missing terminal event, denied submission, invalid receipt or missing file fails closed. Keep existing failure cooldown and escalation semantics. No silent stdout fallback or second paid attempt within the same invocation.
5. On clean execution consume the one validated record. A failed result cannot publish. A success enters unchanged host verification.

## Risks / Trade-offs

- A model may omit the tool or a CLI may withhold it. Test exact tool discovery, permissions, receipts and shutdown with each supported version before migration. Fake clients alone cannot prove provider compatibility.
- The workspace file can affect clean-tree checks. Limit exceptions to host preparation and enforce the full clean-tree gate after cleanup. Keep transcripts, usage and durable summaries outside the checkout.
- The 0.0.6 stream contract still owns terminal execution status, diagnostics and metrics. Reconcile its final-payload wording at implementation time if needed. The planned persistent-worktree change must preserve per-attempt isolation and reject leftover files before reuse.

## Migration Plan

Land protocol and adapter tests before changing dispatch. Require the 0.0.6 streaming and quota functionality and successful compatibility checks before activation. Update issue and fix prompts together with transport selection. Document minimum verified CLI versions and error recovery. Roll back by restoring the previous binary and matching workflow instructions after active work drains. No user login or global configuration migration is required.
