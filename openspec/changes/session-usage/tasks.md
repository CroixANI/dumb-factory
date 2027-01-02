# Tasks

Each engineering task is one PR with tests. Estimates cover changed lines of code and tests, excluding test data. Use synthetic files in package-local `testdata`. Only the maintainer checks real sessions. Leave maintainer steps without `agent:ready`. Record only versions, findings and discrepancies, never logs, identifiers or conversation text.

Run the [repository checks](../../../AGENTS.md#before-opening-a-pull-request) for every PR. Require empty `gofmt -l .` output, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -short -race ./...`, `go build ./...` and `CGO_ENABLED=0 go build ./...`.

Dependencies use task IDs until the release graph assigns issue numbers. The record, provider readers and Statistics page can progress separately. Keep the two readers in separate files. Serialize CLI changes and coordinate edits to the setup, operations and architecture guides with the other 0.0.13 tasks.

## 1. Records and selection

- [x] 1.1 Define the [versioned record](design.md#one-file-per-session) with provider, root ID, category, labels and usage by UTC day and model. Test round trips, token categories, unknown and zero cost, both coverage marks, invalid IDs, unsupported versions and exclusion of private content. Estimate 260 lines.
- [x] 1.2 Blocked by 1.1. Lock one provider and root before reading usage and atomically replace its file under `.sessions`. Test overlapping commands, different roots, failed writes, an unwritable directory and concurrent readers during replacement, including Windows. Estimate 320 lines.
- [x] 1.3 Blocked by 1.2. Apply repeat recording rules under the lock. Test first and repeated categories, lower usage with and without metadata changes, no readable usage, recovery on a later complete reading and a deleted worktree with and without an earlier repository. Estimate 230 lines.
- [x] 1.4 Resolve the original working folder and local GitHub repository without network access. Test relative paths, symlinks, a deleted folder, a linked worktree, missing remotes and rejection of factory runtime paths under cache and temporary roots. Estimate 240 lines.
- [x] 1.5 Blocked by 1.1 and 1.4. Resolve one provider's session metadata to a root and descendants. Test missing and cyclic parents, nested subagents, mismatched IDs, a fork with and without a parent, a subagent in another folder and a factory root. Read only the first entry of unrelated logs. Estimate 310 lines.

## 2. Claude Code

- [ ] 2.1 Maintainer only. Check `CLAUDE_CODE_SESSION_ID`, whether `cost-state` includes subagents and which total a fork inherits. Record the version and findings for the reader tasks. Resolve any conflict with the [accounting rules](design.md#which-usage-counts) before implementation.
- [x] 2.2 Blocked by 1.1 and 2.1. Read Claude Code totals by model and UTC day. Test input with both cache categories, reported cost, several models, two days, missing timestamps, a total across midnight and totals of 100, 80 and 110. Estimate 310 lines.
- [x] 2.3 Blocked by 2.2. Handle logs without totals and incomplete writes. Test repeated message IDs, unknown cost, messages after the last total, a later complete total, a cut last line, a very long line and an unknown format. Check that errors reveal no log contents. Estimate 240 lines.
- [x] 2.4 Blocked by 1.5 and 2.3. Locate Claude Code logs on Linux, macOS and Windows and combine the root and subagent usage according to 2.1. Test inherited usage, omitted or repeated child usage, two paths with the same log folder name and exact selection by initial `cwd`. Estimate 300 lines.

## 3. Codex

- [ ] 3.1 Maintainer only. Check that `CODEX_THREAD_ID` identifies the correct log in both a root and a subagent. Verify that copied calls keep their original thread ID. Record the version and findings for the reader tasks. If either check fails, revise the design before implementation.
- [x] 3.2 Blocked by 1.1 and 3.1. Count `token_usage_record` calls by UTC day and model. Test included cache and reasoning tokens, two models, compaction missing from `token_count`, duplicate responses, gaps in totals, a nonzero starting total with and without a parent or fork, unknown cost and missing call records. Estimate 320 lines.
- [x] 3.3 Blocked by 1.5 and 3.2. Locate current and archived Codex logs on all supported systems and deduplicate responses across the root and its descendants. Test repeated calls and compaction, nested subagents, a fork with and without an original record and a child that repeats its parent's 100 tokens then uses 40. Estimate 320 lines.
- [x] 3.4 Blocked by 3.3. Handle compressed logs without an external decoder. Test a plain copy alongside a compressed copy, compression after a previous recording, compressed logs older and newer than the root, partial coverage and a warning for unidentifiable sessions in folder mode. Estimate 210 lines.

## 4. Command and skill

- [x] 4.1 Blocked by 1.3 and 2.4. Add `dumb-factory session record` for the current Claude Code session. Document usage and exit codes in the operations guide. Test a normal terminal, invalid arguments, missing and conflicting variables, first and repeated recordings, a factory session, failed writes and no network or model calls. Estimate 340 lines.
- [x] 4.2 Blocked by 3.4 and 4.1. Enable Codex in the command. Document verified harness versions and variables in the setup guide. Test both variables together, absent or unsafe IDs, repeated recording in a root and child in either order and failure without readable usage. Estimate 200 lines.
- [x] 4.3 Blocked by 4.2. Implement [folder selection](design.md#sessions-in-a-folder) for both providers. Test an exact initial folder, later directory changes, subfolders, missing folders, links into factory worktrees, an unrelated root and exclusion of the other provider. Verify refusal before log access for a factory folder. Estimate 290 lines.
- [x] 4.4 Blocked by 4.3. Enable per-root batch recording with `--cwd` and document it in CLI help and operations. Test a normal terminal, a missing category, an author and a later fix, repeated calls, a changed category, no matches, one locked or unreadable root among three, compressed logs, reported counts and exit codes. Verify the default still selects only the current root. Estimate 290 lines.
- [x] 4.5 Blocked by 4.4. Add repeatable [task labels](design.md#task-labels) and document them in CLI help and operations. Test ordering, duplicates, replacement, omission, clearing, mixed empty and nonempty flags, long text, line breaks, a non-URL and independent updates across a folder. Check that no label triggers a lookup. Estimate 250 lines.
- [x] 4.6 Blocked by 4.5. Add `.agents/skills/record-session/` and installation instructions for both harnesses. Cover sandbox permissions, separate author and reviewer worktrees, recording after completion, all orchestrator labels and the risk of a shared checkout. Test that the skill's commands parse and its categories and providers match the CLI. Estimate 180 lines.
- [ ] 4.7 Blocked by 4.6. Maintainer only. Add the local Claude skill link, record one real session per provider and compare usage with each harness. Record a T3 Code orchestrator and its author and reviewers in separate worktrees. Confirm that every expected root is present exactly once.

## 5. Statistics page

- [x] 5.1 Blocked by 1.2. Read session records separately in `internal/fleet`. Test a factory owner named `sessions`, a scan that skips `.sessions`, an empty directory, many records, atomic replacement, damaged files and unknown versions. Verify that the hub writes nothing. Estimate 290 lines.
- [x] 5.2 Blocked by 5.1. Aggregate sessions in `internal/stats` by category and provider/model. Test both periods, repository selection, missing repositories, two models over two days, known and unknown cost, a measured zero, partial records and approximate days together. Verify unchanged factory totals and signals. Estimate 320 lines.
- [x] 5.3 Blocked by 5.2. Render [Sessions outside factories](design.md#page) and document coverage in the statistics guide. Test no listed or usable factory, no sessions, omitted records, refresh, escaping, mixed cost coverage, both marks, a 360-pixel viewport and unchanged repository counts. Estimate 340 lines.
- [x] 5.4 Blocked by 4.5 and 5.2. Aggregate each session once by its exact label set. Test one PR across providers, two orchestrators sharing two labels in different orders, unlabeled sessions, period and repository filters, incomplete costs and task rows that sum to the section total. Estimate 230 lines.
- [ ] 5.5 Blocked by 5.3 and 5.4. Show and document task rows, shared usage and `No task`. Test partial and approximate rows, HTML and `javascript:` labels as plain text and a long label at 360 pixels. Verify that the single-task rows exclude shared usage. Estimate 210 lines.

## 6. Integration

- [ ] 6.1 Blocked by 4.6 and 5.5. Exercise both harnesses from synthetic logs to the page with one orchestrator of two PRs and their authors and reviewers recorded by folder. Verify local-only reporting, update the architecture guide and check all five release builds. If cloud publishing has shipped, verify that it omits sessions. Otherwise that change owns the test. Estimate 330 lines.
- [ ] 6.2 Blocked by 4.7 and 6.1. Maintainer only. Record sessions of both harnesses for one week. Compare the totals with each harness, review the categories and document discrepancies before acceptance.
