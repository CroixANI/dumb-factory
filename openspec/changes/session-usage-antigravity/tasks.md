# Tasks

Each task is one pull request with its tests and documentation. Before each pull request run the AGENTS.md checks: `gofmt -l .`, `golangci-lint run ./...` with 2.16.0, `go vet ./...`, `go test -run '^TestSource(Comments|Assets)' .`, `go test -short -race ./...` and `CGO_ENABLED=0 go build ./...`.

All tasks are blocked by [session usage](../session-usage/tasks.md), which must be in `main` first. Only the maintainer check 1.1 can start earlier.

## 1. Recording

Tests use small synthetic files in `testdata`, never real ones.

- [ ] 1.1 Maintainer check, not for an agent: on real Antigravity files, confirm their folders for the CLI and for sessions started by another program, the tables, and the number, type and meaning of each field that [the design](design.md#antigravity-files) uses. Cover a long session, a repeated attempt, context compaction, a subagent, a fork, a call without a time and a call without output. Confirm that a running session has a write-ahead log with an index file. Find out how a file shows a fork, the point of the copy and the difference to a subagent, and which field proves a zero for a missing input or output total. Compare the totals with the usage that Antigravity shows. Find the variable that gives a command its session ID. Record the result and the checked versions in the design before 1.2 starts.
- [ ] 1.2 Blocked by 1.1. Read one consistent state of a SQLite file and its write-ahead log with the Go standard library. Test committed frames, a valid uncommitted tail, frames of an older salt, a cut frame, a frame with a wrong salt, a missing index, an index of another log, two different copies of its header, an empty log, a checkpoint during reading, a log of the same size that is reused during reading, files that never stop changing, a rollback journal, size limits, and that no file is created or changed. Test separately a commit that is already in the main file while its frames in the log are damaged, or its last frame is gone, with an intact earlier commit in the log. An unstable or damaged state fails, never returns mixed pages and keeps an earlier record.
- [ ] 1.3 Blocked by 1.2. Read ordinary tables from this state. Test all page sizes that SQLite allows, tables over several levels, values on overflow pages, an empty and a damaged file, a loop between pages and size limits. Create the test files once and keep them in `testdata`.
- [ ] 1.4 Blocked by 1.3. Add Antigravity. Test exact token categories, days and models, compaction, repeated attempts, a repeated response ID, subagents, unknown cost and a complete session that is not partial. Test times: a first and a last call without one, one between calls of the same day and of two days, and no time at all. Test forks: a fork alone, both orders of recording a fork and its original, a copied compaction and an unclear point of the copy. Test checked values: no token fields, only the input missing with cache reads present, only the output missing, a wrong type, a cut number, an overflow, a wrong output total, and a real zero output. Test that columns with prompts, answers and tool results are not read.
- [ ] 1.5 Blocked by 1.4. Add Antigravity to `--cwd`, the skill and the documentation. Test `--cwd` with two root conversations and a subagent in one folder and a conversation in another one. Extend the test: the providers of the skill now equal those of the command.
- [ ] 1.6 Blocked by 1.5. Maintainer step, not for an agent: run the skill in one real Antigravity session, record one Antigravity thread of T3 Code with `--cwd`, and compare the records with the usage that the harness shows.

## 2. Integration

- [ ] 2.1 Blocked by 1.5. Extend the end-to-end test and `docs/statistics.md` with Antigravity and check that all five release targets build.
- [ ] 2.2 Blocked by 1.6 and 2.1. Maintainer acceptance, not for an agent: record Antigravity sessions for a week, compare the totals with the harness and review the categories.
