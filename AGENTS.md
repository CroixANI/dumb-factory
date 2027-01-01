# dumb-factory

A terminal agent written in Go. It picks an unblocked GitHub issue, launches a coder such as `claude`, waits for the pull request to merge and repeats.

## Repository workflow

- Use English for repository content, including code, documentation, OpenSpec changes, commits and pull requests.
- Work on a dedicated branch and submit changes through a pull request.
- Never merge a pull request, enable auto-merge or use `--admin`.
- Never commit secrets, tokens or `.env` files.
- Keep `CLAUDE.md` as a reference to this file via `@AGENTS.md`.

## Temporary files and worktrees

- When a task needs temporary files, create one directory for it with `mktemp -d`. Keep clones, logs, test binaries and extra worktrees there. Point `TMPDIR` and `GOTMPDIR` at it for Go commands.
- Use the default Go and lint caches. If they are not writable, put a temporary cache inside the task directory.
- Delete that directory before you finish, even after a failed check. First remove every worktree inside it with `git worktree remove`, without `--force`. If Git refuses, keep the directory and report its path to the maintainer. Delete only what you created.
- After your pull request is merged, confirm on GitHub that it is merged and that its head commit equals your local branch tip. Squash merges do not show up in `git branch --merged`. Then run `git worktree remove <path>` without `--force` and `git branch -D <branch>`. If the commits differ, keep both and tell the maintainer.
- Leave factory-created worktrees and local branches alone. Never delete a factory branch or force-push to it.
- If you cannot remove the worktree, for example because you are running in it, give the maintainer the exact command.

## Manual repair of a factory pull request

Leave remote factory branches alone unless the maintainer explicitly asks you to get a specific pull request ready to merge and automation has stopped for that pull request. You can then complete these steps without asking again.

1. Fix and test the change in your own worktree on a separate local branch.
2. Verify the pull request's head branch and commit on GitHub. Push fixes only as a fast-forward to that remote branch. If the head changed, inspect the new commits and retest before pushing.
3. Once the blocking issues are resolved, remove the applicable `automation-stopped` or `needs-human-review` label and mark the pull request ready for review.

## Architecture

- Run one local factory instance per repository. Different repositories can run concurrently. Use slots for parallel work within a repository.
- Use one goroutine to write shared telemetry. Store JSON and JSONL outside temporary worktrees.
- Use only the Go standard library, including in tests. Build with `CGO_ENABLED=0`.
- Embed HTML, CSS and vanilla JavaScript in the single binary. Keep the offline dashboard self-contained. Avoid frontend build tools, external libraries and CDNs.

## Runtime contract

- Support GitHub only. On Linux, macOS and Windows, rely only on the factory binary, Git, GitHub CLI (`gh`) and the configured agent tools.
- Invoke programs directly through their CLIs or supported protocols, including ACP. Never depend on a shell, system utilities or service managers, including in generated hooks and recovery paths.
- Keep shell scripts and interpreter calls out of application code and tests. Use `internal/testcmd` for fake executables and Go APIs for file operations, timing and process control.

## Text and embedded resources

- Store prompts, Markdown messages, GraphQL operations, JSON schemas, HTML, CSS and JavaScript in separate files next to their owning package. Embed runtime assets with `//go:embed`.
- Follow `internal/prompts` and `internal/delivery/comments` for text templates. Use `text/template` for text and `html/template` for HTML. Parse trusted templates once and pass external content only as data.
- Keep validation, normalization and decisions in Go. Avoid building document templates with concatenation, `fmt.Sprintf` or `strings.Builder`.
- Keep short errors, log messages, identifiers, regular expressions, CLI arguments and protocol constants close to the code that uses them.
- Put large test inputs and expected outputs in package-local `testdata`. Preserve whitespace and final newlines where they affect compatibility. Pin line endings with `.gitattributes` when exact bytes matter.
- Review dynamically assembled text and commands manually. The source checks detect common literal patterns.

## Documentation

- Write short, factual sentences in plain English: one idea per sentence, active voice, the same term for the same thing. Do not use sales language.
- State each fact in one place and link to it from the others. The README is an entry point. Reference detail goes in `docs/`, and interface details in `docs/design/`.
- Document behavior that a reader can observe: commands, flags, files, defaults, outputs and failure modes. Do not retell code, internal contracts or implementation steps that a test or the source already states.
- Keep planned and shipped behavior apart. Mark planned work as planned.
- Give a separate document to each topic that grows past a few screens, such as the dashboard or the hub. Leave a one-line pointer where the topic was.
- Keep every heading that another document links to, or update all links in the same pull request.
- Verify each claim about flags, defaults, files and exit codes against the source before you write it.
- To trim documentation across the repository, follow `.agents/skills/docs-trim/SKILL.md`.

## Code style

- Do not add comments in Go, JavaScript, HTML or CSS, including tests and embedded code. This includes GoDoc, TODOs, FIXMEs, linter suppressions and commented-out code.
- Keep only necessary `//go:build` and `//go:embed` directives.
- Choose descriptive names. Simplify complex logic or extract a function when it needs explanation.
- Use OpenSpec only for large changes: work that spans several pull requests or makes a new architectural decision. Describe smaller work in its issue.
- Cover expected behavior with tests.

## Before opening a pull request

For a factory issue or repair with checks explicitly assigned to the host, run focused tests for the changed behavior and format the files you changed. Leave the listed host checks to the factory. Run any required checks it does not cover. Report only checks you ran.

This also applies to checklists in issues and OpenSpec tasks. The host's test check satisfies an item that asks for `go test -race ./...`. Any other check on the host's list satisfies its item too. Do not repeat these checks.

For other work, run the full list:

- `gofmt -l .` must print nothing.
- Run `golangci-lint run ./...` with version `2.16.0` and `.golangci.yml`.
- Run `go vet ./...`.
- Run `go test -run '^TestSource(Comments|Assets)' .`.
- Run `go test -short -race ./...`.
- Run `CGO_ENABLED=0 go build ./...`.

Outside CI, `go test -short -race ./...` skips by default the `internal/delivery` tests that start processes. Pull request CI runs them. When you change code that such tests cover, run the focused tests with `DUMB_FACTORY_TEST_PROCESSES=1` or without `-short`. See [Test tiers](CONTRIBUTING.md#test-tiers).

A pull request does not need the full suite without `-short`. It runs nightly, before a release and on manual request. See [CI and nightly tests](CONTRIBUTING.md#ci-and-nightly-tests).
