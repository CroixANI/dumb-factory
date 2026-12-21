# Design

## Context

The poller owns repository locking, quota handling, publication and telemetry. A harness launches a separate MCP child. ACP or another session protocol carries instructions and lifecycle events. MCP returns one domain result. Changing the return path alone cannot overcome a large input limit.

## Goals / Non-Goals

Support read-only review first, then reuse the same channel for coding. Keep the Go stdlib binary, existing CLI logins and current headless paths. Exclude progress reporting, worktree redesign and provider-wide migration.

## Decisions

### Child protocol

Route `dumb-factory mcp --issue <N>` before setup, logging, repository locking or GitHub access. Require host-supplied repository, run, role, attempt and absolute private directory. For reviews bind the base, head and round as well. Use direct argv and child-scoped settings. The harness owns both stdio pipes.

Use bounded newline-delimited UTF-8 JSON-RPC with one compact flushed response per request, exact string/integer IDs, stderr diagnostics and no replies or tool execution for notifications. Reject duplicate keys, trailing values and invalid parameters. Bound frames to 1 MiB and stop on oversize, EOF or broken pipes. Return protocol errors for invalid requests and sanitized tool failures via isError.

- [Modern MCP](https://modelcontextprotocol.io/specification/2026-07-28/server/discover) supports server/discover and inline versioned requests without a handshake. Validate version metadata. Return supportedVersions, tools capability, server identity in _meta, resultType, ttlMs and cacheScope. Exercise the full discovery response because a reduced fixture failed on Codex 0.177.3.
- [Legacy MCP](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle) negotiates initialize and notifications/initialized before tool access. Support ping, tools/list and tools/call. Keep protocol state local to the child. Discovery probes can restart a child without consuming the attempt.

### Domain and storage

Select a fixed schema from the host role. Validate the existing ReviewResult (verdict, summary, comments with file, line, severity and comment) or CoderResult (success/failed status, explicit nullable prUrl, nonblank summary and optional nullable branch, prTitle and prBody). Reject extra fields and role mismatches. Constrain submit_review severity to critical, major, minor or suggestion in both the schema and validator. Preserve the existing headless parser and host blocking rules. Never accept identity, destination, cost, duration or transcript paths from the model.

Allocate a private random attempt directory under the owning runtime root outside the checkout. Use at least 128 random bits for identity. Place configuration and a versioned identity-bound result there. Use confined, exclusive creation and atomic no-replace publication (e.g. close a private temporary file, then hard-link within that directory). Refuse unsupported filesystems or redirected paths. Acknowledge only after publication. Competing children cannot overwrite a result. The host checks ownership, bounds, identity and schema again. Same-user processes are not an authentication boundary.

### Integration and failure order

Pass an absolute executable and argument vector to the ACP client via session/new.mcpServers. Scope each session to one attempt. Require demonstrable read-only operation and no interactive permission grants. Never rewrite project or user settings. Keep the session adapter responsible for timeouts, concurrent pipe draining and child shutdown.

1. Cancel or time out before consuming any submission. Classify verified provider failures before missing results. An unexplained exit code 3 alone cannot trigger a quota pause.
2. On confirmed quota exhaustion retain the logical round under the existing coordinator and use new attempt identities on recovery. Preserve single-run failure behavior.
3. Require clean terminal status and child shutdown, one valid result and successful temporary cleanup before applying the verdict. Reject failed, stale, denied or missing submissions. Never scrape stdout or replay a paid turn to compensate.
4. Preserve head, branch, remote, mergeability and human merge gates. Only the host publishes results or updates the shared telemetry writer.

## Risks / Trade-offs

Discovery does not prove a model will submit unattended. Verify on supported CLI versions with disposable fixtures. Fail closed if the sandbox blocks the private directory. Never relax permissions. On cancellation reap descendants, clean only owned temporary state and leave durable transcripts outside the checkout. After abrupt termination never adopt a leftover result. Roll back via explicit headless configuration on subsequent runs.
