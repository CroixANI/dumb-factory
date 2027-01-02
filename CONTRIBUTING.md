# Contributing to dumb-factory

We welcome pull requests from forks. You can submit a change without a
linked issue. Only the repository owner and invited collaborators can create
issues. We use them to plan releases and manage the factory's work queue.

For a bug fix, include a minimal reproduction, the expected behavior and
your operating system. For a larger change, open a draft PR with a small
initial implementation and explain the approach before investing more time.

For security concerns use [private reporting](SECURITY.md). Remove credentials,
personal paths, private URLs and agent transcripts before sharing examples.

## Send a change

1. Fork the project and create a topic branch from current `main`.
2. Read [AGENTS.md](AGENTS.md) and the [architecture](docs/architecture.md).
   Keep each PR focused. Update the
   relevant English documentation and tests.
3. Use the Go standard library only. Keep the dashboard embedded and offline.
   Tests must use fake agents and disposable repositories. Never require paid
   calls, live credentials or a developer's personal configuration.
   Keep Go, JavaScript, HTML and CSS free of comments, including tests.
   Only required `//go:build` and `//go:embed` directives are allowed.
   Record design rationale in OpenSpec and cover behavior with tests.
4. Run the checks below with Go 1.27 and golangci-lint 2.16.0.
5. Open a PR with the motivation, validation results and any remaining risk.
   Link an issue when applicable. Maintainers review and merge changes.

```sh
gofmt -l .  # expect no output
golangci-lint run ./...
go vet ./...
go test -short -race ./...
CGO_ENABLED=0 go build ./...
```

Check your Git author and committer settings before committing. Use your
[GitHub noreply address](https://docs.github.com/en/account-and-profile/how-tos/email-preferences/setting-your-commit-email-address)
if you want to keep your email private. Do not include secrets or local state.

Opening an issue or PR does not authorize an agent run. Maintainers reserve
`agent:ready` for reviewed work. Follow the [code of conduct](CODE_OF_CONDUCT.md).
Contributions are covered by [MIT](LICENSE) unless explicitly identified
as third-party material with compatible terms.

## CI and nightly tests

Live dashboard tests probe loopback independently. Outside CI, an OS permission denial skips only the tests that need live sockets. With `CI=true`, which GitHub Actions sets, a denied probe is a failure. To confirm locally that these tests ran, use `CI=true DUMB_FACTORY_TEST_PROCESSES=0 go test -short -race ./...` on a host with loopback. With `CI=true`, the short suite needs the switch from [Test tiers](#test-tiers).

Pull requests and pushes to `main` run the short and process tiers with
`-short -race`. See [Test tiers](#test-tiers).

The two required checks are `lint` and `test`. The `lint` job passes only when
four parallel jobs succeed. `lint source` checks formatting and runs
golangci-lint. `build release targets (Go 1.21.0)` and
`build release targets (Go 1.27)` build all five release targets with
`CGO_ENABLED=0`. The minimum build sets `GOTOOLCHAIN=local` to prevent automatic
upgrades. `vet release targets` runs `go vet ./...` for Linux. It also vets
`darwin/arm64` and `windows/amd64` with `CGO_ENABLED=0`.
Formatting, lint, vet and tests run on Go 1.27.

The `test` job passes only when all these parallel jobs succeed:

| Jobs | Tests |
| --- | --- |
| `test delivery (1/9)` to `(9/9)` | `internal/delivery` |
| `test root (1/4)` to `(4/4)` | the root package |
| `test git (1/2)` to `(2/2)` | `internal/git` |
| `test other packages` | every other package |

The parts of a package are computed from `go test -list`. Each test belongs to
exactly one part, and a new test joins a part automatically. Use the same command
to run one job locally. Set the switch from [Test tiers](#test-tiers) to run the
same `internal/delivery` tests as CI:

```sh
go run ./scripts/testshard root 1/4 -short -race
go run ./scripts/testshard rest -short -race
```

### Test tiers

| Tier | What it adds | Local command |
| --- | --- | --- |
| Short | every test outside the next two tiers | `go test -short -race ./...` |
| Process | `internal/delivery` tests that start processes, such as `git` or fake `gh` and agent executables | the same command with `DUMB_FACTORY_TEST_PROCESSES=1` in the environment |
| Full | expensive integration scenarios: the legacy CLI recovery flow, extended restart and intervention cases, and real process delays | `go test -race ./...` |

Each tier includes the tiers above it. Without `-short` every tier runs, and the
switch has no effect. Only the value `1` turns the switch on. Other packages
ignore the switch. Their tests that `-short` excludes run only in the full tier.

With `-short` and without the value `1`, process tests are skipped outside CI.
In CI, where the variable `CI` is not empty, they fail instead. A CI job cannot
lose them by accident. To skip them in CI on purpose, set the switch to `0`.

The factory host runs the short tier. Its checks inherit the environment of the
factory process. If `CI` is not empty there, even with the value `false`, set the
switch to `0` in the same environment.

Every `test ...` job in CI sets the switch, so a pull request runs the process
tier before merge. A test in
`scripts/testshard` reads `.github/workflows/ci.yml` and fails if a step that runs
short tests does not set the switch to `1`. It reports common mistakes early. It
does not recognize every way to write a workflow. Nightly, manual and release runs
use the full tier.

After a change to code that process tests cover, run the affected tests with the
switch:

```sh
DUMB_FACTORY_TEST_PROCESSES=1 go test -short -race -run '^TestResumeStep' ./internal/delivery
```

New tests run in the short tier by default. In `internal/delivery`, call
`requireProcessTier(t)` first in a test that starts a process. If only some
subtests start one, make the call first in those subtests. A test that installs a
fake executable only to detect forbidden calls starts no process and stays in the
short tier. A fixture that always starts a process makes the call itself. Keep the
publication matrix, preserved push checks, recovery smoke tests and CI retry
budget out of the full tier, so that pull requests run them. Use
`requireFullSuite(t)` in individual delivery tests only for expensive
integration scenarios, not in shared fixtures.

### Test time budget

In a pull request, each of these jobs has a budget of 120 seconds. The
`test-budget` job compares the time of every job with the budget and lists the
times in its log and job summary. The jobs run in parallel, so the budget applies to the
slowest job. The times are not added up.

The time covers the whole run of `scripts/testshard`: test listing, compilation,
linking and execution. The wait for a runner, the environment setup and the
compilation of `scripts/testshard` itself are not included.

In a pull request, `test-budget` fails when a job takes more than 120 seconds,
has no valid time record from its latest attempt or does not succeed. It also
fails when the download of the records fails. It is not a required check. It never
stops the tests. Pushes to `main`, manual runs and releases have no time limit.
There `test-budget` only reports the times, and a failure of the job itself does
not fail the workflow. The nightly workflow does not measure the budget.

If a job exceeds the budget, make its tests faster or split it into more parts.
Change the `matrix.shard` list and the `outputs` of the job and the part counts in
the `test-budget` job together. A test in `scripts/testshard` compares them.

### Go cache in CI

In a pull request, the `test ...` jobs restore the newest Go cache saved on
`main`. The cache holds build outputs and test results. A package whose inputs
did not change reports `(cached)`. Each push to `main` starts with an empty
cache, runs all tests and saves one cache per job. The cache key contains the
job, a digest of `.github/workflows/ci.yml` and the output of `git --version`.
A pull request that changes the workflow, or a runner with another Git version,
restores no cache. The nightly, manual and release runs use `-count=1` and reuse
no test results.

Go compares the modification times of the files that a test opens, and a
checkout sets new times. Before the tests, `go run ./scripts/contenttimes` sets
the time of every tracked file and directory to a value derived from its
content. It skips symlinks. Some root package tests list the repository root,
which contains `.git`. Each checkout sets a new time for `.git`, so the
`test root` jobs that run these tests never reuse their results. The other
`test root` jobs can report `(cached)`. Go does not record a file that only a
child process reads. Avoid tests that depend on such a file.

### Full suite and other platforms

Windows and macOS also run the restricted PATH test on native runners.
Trigger **CI** manually for all checks with the full suite: open the **Actions**
tab, select **CI**, then **Run workflow** and the branch. The same jobs then run
with `-race -count=1`. Tag and milestone releases require that same full workflow
before publishing.

Run `go run ./scripts/release targets` to list the CI platforms or
`go run ./scripts/release targets 1.2.3` to see the release build order and
filenames without publishing. Both use the [release target table](scripts/release/targets.go).

**Nightly integration** runs `go test -race -count=1 ./...` on Linux at
02:17 UTC daily. A scheduled test failure opens a `type:bug` issue with the
commit, run link and up to 20 failing test names. Further failures are
comments on the same open bot issue. Close it once the fix is verified.
Manual runs, cancellations and setup failures do not open issues.

The same workflow runs the full suite with `-count=1` and without `-race` on
`macos-latest` and `windows-latest`. On each system one job tests every package
except `internal/delivery`. `internal/delivery` runs in parts through
`scripts/testshard`: 4 parts on macOS and 12 on Windows. Process start-up is
slower on these runners, and the whole package does not fit in the 10-minute
`go test` limit. Each job lists its failing tests and packages in the job
summary. These jobs are not required checks, and their failures do not open or
update the incident issue.

For this repository's private queue the scheduled reporter applies
`agent:ready` to a new incident. On public or internal repositories the
maintainer must review the issue and apply the label personally. The reporter
never restores a removed label. Only the reporting job can write issues.
It does not check out the repository or run project code.

## Release tag token

When a release milestone closes, the **Release** workflow verifies the commit,
pushes the annotated tag `release/X.Y.Z` and publishes the release. GitHub
rejects some of these writes from `GITHUB_TOKEN` if a workflow file changed on
`main` after that commit. The Actions secret `RELEASE_TAG_TOKEN` avoids this. The
maintainer creates it as a fine-grained personal access token:

- Token owner: the repository owner. The workflow resumes a draft release only
  if `github-actions[bot]` or, with the secret set, the repository owner created it.
- Repository access: this repository only.
- Permissions: `Contents: write` and `Workflows: write`.
- Expiry: replace the secret before the token expires. An expired token makes
  the release fail. The workflow does not fall back to `GITHUB_TOKEN`.

The workflow uses this token to push the tag, create the draft release and
publish the draft. These are the writes for which GitHub
[can require the `Workflows` permission](https://docs.github.com/en/rest/releases/releases#create-a-release).
All other calls use `GITHUB_TOKEN`. Without the secret every call uses `GITHUB_TOKEN`.

A tag pushed with `RELEASE_TAG_TOKEN` starts a second **Release** run for the
same version. That run verifies the commit again and waits for the first run to
finish publishing. It changes nothing if the release is complete and resumes the
publication if it is not.

If the push of the tag fails, set or replace the secret. Then create and push
the tag yourself. Use the commit that the failed run verified and credentials
that can update workflow files:

```bash
git tag -a release/X.Y.Z <commit> -m "Release X.Y.Z"
git push origin refs/tags/release/X.Y.Z
```

The pushed tag starts the **Release** workflow, which verifies the commit and
publishes the release. Check the commit before you push: the
`protect-release-tags` ruleset forbids moving and deleting release tags.

If the tag exists and the creation or publication of the release fails, set or
replace the secret and rerun the failed job.
