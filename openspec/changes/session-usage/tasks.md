# Tasks

Each task is one pull request with its tests and documentation. Before each pull request run the AGENTS.md checks: `gofmt -l .`, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`.

The change needs tasks 2.2 and 3.1 of `fleet-statistics`.

## 1. Recording

- [ ] 1.1 Add a package that reads the usage of one Claude Code session by UTC day and model, and the versioned record with its atomic write. First check whether `cost-state` includes the work of subagents. If it does not, add their logs. Use small synthetic logs in `testdata`, never real ones. Test cumulative totals, a session over midnight UTC, several models, entries without a time, a falling counter, repeated entries of one answer, a log without `cost-state`, a cut last line, a very long line, a log that grows during reading, an unknown format, a failed write that keeps the earlier record, and that no text of the log reaches the record or an error.
- [ ] 1.2 Blocked by 1.1. Add `dumb-factory session record` for Claude Code with its usage text and its entry in `docs/operations.md`. Test the current session, `--provider` with `--session` and each flag alone, no session, an unknown category, a first record without a category, a repetition with and without one, a session of a factory, a folder without a Git remote, a worktree, a deleted working folder, a session ID that contains path parts, an unwritable state directory and exit codes. Use Go file APIs for the default log locations on Linux, macOS and Windows.
- [ ] 1.3 Blocked by 1.2. Add Codex. First check whether `CODEX_THREAD_ID` gives a command its session ID and how logs name subagents and forks, and record the result in `docs/tool-setup.md`. If it does not, the skill passes the flags. Test cumulative totals by model, a model change, unknown cost, archived logs, subagents, and a fork that repeats the usage of its parent.
- [ ] 1.4 Maintainer check, not for an agent: on real Antigravity files, confirm their folders for the CLI and for sessions started by another program, the tables, the fields and the output check in [the design](design.md#antigravity-files). Compare the totals of one session with the usage that Antigravity shows, and find how a command learns its session ID. Record the result in the design before 1.5 starts.
- [ ] 1.5 Blocked by 1.4. Add a read-only SQLite reader for ordinary tables with the Go standard library. Test pages of all sizes that SQLite allows, tables over several levels, values on overflow pages, a write-ahead log with committed, uncommitted and damaged frames, a file that another process changes during reading, an empty and a damaged file, limits for file and value size, and that no file is created or changed. Create the small test files once and keep them in `testdata`.
- [ ] 1.6 Blocked by 1.3 and 1.5. Add Antigravity. Test usage by day and model, unknown cost, subagents, a repeated response, a row that fails its check, a file without a readable row, unknown fields and that the tables with the conversation are not read.
- [ ] 1.7 Blocked by 1.6. Add the skill in `.agents/skills/record-session/` with its link in `.claude/skills/`. Document how to install it for other projects in all three harnesses and which permission a sandbox needs. Check it in one real session of each harness and compare the record with the usage that the harness shows.

## 2. Page

- [ ] 2.1 Blocked by 1.2. Read the records in `internal/fleet` apart from the overview, compute the totals in `internal/stats` and add the section to the Statistics page. Test both periods, one repository, sessions without a repository, unknown cost, partial and damaged records, a newer version of the record, nothing recorded, many records, escaping, refresh, a phone at 360 pixels, and that all other figures and signals stay unchanged. If `cloud-publishing` has shipped, test that its output contains no sessions. Otherwise that change adds the test.

## 3. Integration

- [ ] 3.1 Blocked by 1.7 and 2.1. Add an end-to-end test from a recorded session to the page. Describe the section, its categories and its limits in `docs/statistics.md`, update `docs/architecture.md` and check that all five release targets build.
- [ ] 3.2 Blocked by 3.1. Maintainer acceptance, not for an agent: record sessions of all three harnesses for a week, compare the totals with the harnesses and review the categories.
