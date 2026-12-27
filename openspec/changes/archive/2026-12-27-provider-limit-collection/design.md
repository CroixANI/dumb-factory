# Design

## Context

The page, the pace projection and the API format exist: `store.ProviderLimits`, `internal/dashboard/limits.go` and item 1 of `docs/design/missing-data.md`. `Writer.publish` always publishes an empty list. This change fills it.

The Agent Client Protocol reports context size and session cost, not account limits. Each provider therefore needs its own source. ACP remains a transport for Antigravity roles only.

Checked on 2026-12-26 with Claude Code 2.1.346, codex-cli 0.177.3 and agy 1.6.4:

| Provider | Source | Evidence |
| --- | --- | --- |
| Claude, passive | `rate_limit_event.rate_limit_info.unifiedWindows` in the headless stream | Present in every Claude transcript of a local factory. The field is not documented. |
| Claude, active | `/usage` in headless mode, `usage_report.rate_limits.limits[]` | Documented as experimental. A run with a claude.ai login reported zero turns and zero cost. |
| Codex | App Server `account/rateLimits/read` | Documented and in the generated stable schema. Without a login it answers that authentication is required. Run with an account on 2026-12-27, without a thread or turn. The weekly window can arrive as `primary` without a `secondary`. |
| Antigravity | `agy usage --json` | The command is documented, its JSON is not. A run with a consumer login returned both groups with the fields below. |

## Goals / Non-Goals

**Goals:** show real values for Claude without extra calls. Make another provider one adapter. Keep collection unable to affect work.

**Non-Goals:** pausing by percentage or by model group. Quota detection for Codex and headless Antigravity. Moving Codex or Claude roles to another transport. More than one account per provider. Sharing readings between factories. Showing plans, credits or per-model weekly windows.

## Decisions

### Passive first, active only to fill gaps

Claude reports its windows several times during a run, so a busy factory needs no polling. The background collector skips a provider whose newest reading is younger than the interval. The alternative, polling every provider on a fixed schedule, starts processes for values the factory already has.

### Passive path

The Claude decoder reports windows through an optional callback next to `OnProgress` on the coder and reviewer. `internal/delivery/telemetry.go` passes them to the writer. The callback receives a small type owned by `runner`, because `store` imports `runner`. `decodeClaudeRateLimit` and quota detection stay as they are. Tying the values to the result instead would show them only after the run.

### Active path

A new package `internal/limits` owns the adapters and a collector started and stopped by the root. One goroutine plans the reads, and each running read has its own, so a slow provider does not delay the others. It does not use the background pass for GitHub outcomes: a slow provider program would delay reconciliation.

- An adapter returns validated entries or a reason code: `not_installed`, `not_signed_in`, `unsupported`, `timeout`, `malformed`, `model_used` or `error`.
- Programs start directly with fixed arguments, in an empty temporary directory, with a 30-second limit, isolated process group and bounded output. The repository directory could load project hooks and settings.
- The binary is the one configured for the coder, then the reviewer, then the default name of the provider.
- Failures double the interval of that provider up to two hours.
- Every finished pass queues a writer update, so an idle page also ages its readings. A pass runs at least once per interval, also when no provider is read.

| Provider | Call | Mapping |
| --- | --- | --- |
| Codex | `codex app-server`: `initialize`, `initialized`, `account/rateLimits/read` with `excludeResetCreditDetails`, then close stdin | Prefer `rateLimitsByLimitId`, otherwise `rateLimits`. `windowDurationMins` 300 is `5h` and 10080 is `weekly`, whether the window is `primary` or `secondary`. The bucket `codex` is the shared quota; another bucket becomes a group with `limitName` as label. |
| Claude | `claude -p "/usage"` with `--safe-mode`, stream JSON, no tools, no MCP servers and no session persistence | `kind` `session` is `5h`, `weekly_all` is `weekly`. `percent` is already 0 to 100. `weekly_scoped`, a separate window of one model, is ignored. |
| Antigravity | `agy usage --json` | `gemini-*` buckets are group `gemini`, `3p-*` are `claude-gpt`. Used is 1 minus `remaining_fraction`. A missing reset or one at the Unix epoch is unknown. Buckets with another prefix are ignored. |

The answers have this shape, shortened and with invented values. The `usage_report` belongs to a stream record before the final `result` record. An unused Antigravity window has no `reset_time`.

```json
{"usage_report": {"rate_limits": {"limits": [
  {"kind": "session", "group": "session", "percent": 12, "resets_at": "2026-12-27T02:30:00+00:00", "scope": null},
  {"kind": "weekly_all", "group": "weekly", "percent": 34, "resets_at": "2027-01-01T01:00:00+00:00", "scope": null},
  {"kind": "weekly_scoped", "group": "weekly", "percent": 0, "resets_at": "2027-01-01T01:00:00+00:00", "scope": {"model": {"display_name": "Example"}}}
]}}}
```

```json
{"command": {"data": {"groups": [
  {"name": "Gemini Models", "buckets": [
    {"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.75, "reset_time": "2026-12-27T11:00:00Z"},
    {"id": "gemini-5h", "window": "5h", "remaining_fraction": 0.4, "reset_time": "2026-12-26T22:30:00Z"}]},
  {"name": "Claude and GPT models", "buckets": [
    {"id": "3p-weekly", "window": "weekly", "remaining_fraction": 0.5, "reset_time": "2026-12-30T23:00:00Z"},
    {"id": "3p-5h", "window": "5h", "remaining_fraction": 1}]}
]}}}
```

The Claude stream reports a fraction, its usage command a percentage. Each adapter converts its own unit and has a test for it.

### A row shows the reported windows

Some accounts have only a weekly window: a Codex account reported one window of 10080 minutes and no second one. A fixed pair would show `no data yet` and an empty five-hour bar for ever. A row with a reading therefore draws only the windows in it, and the bar takes the first of them. A row without a reading keeps both, because the factory does not know yet which windows exist. The page decides this at render time, so the adapters, the stored readings and the API do not change. A source that omits a window only once hides it until the next reading.

### Ten minutes

Ten minutes is 3.3% of a five-hour window. In 54 local Claude runs the used share of that window grew by a median of 7.7 points in ten minutes, and by 20.8 at most. That is precise enough for a display that controls nothing. Every read starts a process, and the Claude usage service limits its own request rate. Five minutes is the lowest accepted value.

A reading is stale after 30 minutes. The longest accepted interval is 15 minutes, so a stale reading always means that reads were missed. The page computes staleness from the snapshot and observation times. It is not stored and not part of the API.

### Antigravity is opt-in

The Antigravity FAQ allows the unmodified CLI in headless mode and from another harness. A forum answer of 2026-11-23 calls automated polling of the usage command unsupported and risky on consumer plans. The account risk belongs to the operator, so the factory reads this source only when `providers` names it, and the documentation states the risk.

### Configured providers always keep their row

The row also carries the provider status and pause facts. `providers` therefore selects what is read, not what is hidden.

### Storage

`Writer.RecordLimits(provider, observedAt, entries)` replaces all entries of the provider and ignores an older reading. `limits.json` has its own schema version and is written atomically, like `releases.json`. The change comparison ignores the observation time. Limits do not enter `state.json`.

## Risks / Trade-offs

- Undocumented Claude or Antigravity fields change → strict decoding yields no value, the row turns stale and the log names the reason. Runs are unaffected.
- A later Claude Code version answers `/usage` with a model turn → the call has no tools and a budget of 0.01 USD, and a result with turns or cost records nothing and stops the reads of that provider until a restart, with the reason `model_used`.
- Opening a provider program may refresh its login → the program does this itself, as in any other call. The factory never touches the files.
- Signed-out agy may open a browser → reads are opt-in, stop after 30 seconds and back off.
- Usage outside the factory moves between two reads → the row shows its observation time.
- Factories of several repositories read separately → at most one read per provider, repository and interval.

## Migration Plan

Each pull request works alone. A rollback leaves an unused `limits.json` and an ignored configuration object. Archive after `dashboard-sections`.
