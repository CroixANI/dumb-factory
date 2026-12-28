# `dumb-factory` Tool Setup & Configuration Guide

This guide covers how to install, configure, run and troubleshoot `dumb-factory`.
To prepare a target GitHub repository (templates, labels, OpenSpec, skills), see [repo-setup.md](./repo-setup.md). For the repository lock, run history and dashboard, see [operations.md](./operations.md).

---

## 1. Prerequisites

Ensure the following tools are installed and on `PATH`:

- **Go** 1.21 or later for source builds. Use Go 1.27 to match the release builds and test suite.
- **`git`**
- **`gh` CLI** authenticated (`gh auth status`)
- **Coder CLI** for the configured provider, authenticated and working in headless mode: `claude` (Claude Code), `agy` (Antigravity) or `codex` (OpenAI Codex CLI)
- **Reviewer CLI** (only when `reviewer` is configured), from the same list; it may differ from the coder

### Runtime dependency audit

The installed factory runs directly on Linux, macOS and Windows. Give it a GitHub clone, Git, authenticated `gh`, and the configured headless agent executables. A configured absolute path also works for an agent installed outside `PATH`. For Windows, point it at an executable that can be launched directly. The factory passes the arguments directly to that executable.

| Runtime path | What executes |
| --- | --- |
| Issue delivery and recovery | The factory invokes Git for refs, worktrees, merge checks and publication. Resume uses the same Git and GitHub clients. The preserved-fix guard is a private copy of the factory executable (`pre-push.exe` on Windows). Failure to execute the guard stops publication. |
| GitHub and release milestones | The factory invokes `gh` with individual arguments, decodes JSON in Go, and supplies the archive date itself. The `--jq` option in GitHub queries is implemented by `gh`. |
| Coder and reviewer | The factory starts the configured CLI directly. Native ACP uses the configured Antigravity executable and launches the factory itself as a stdio MCP server. A harness tool named `Bash` is part of that harness's permission interface. |
| State and dashboard | Go handles files, locking, process cancellation and the embedded HTTP dashboard. The operator can start the binary directly on each OS. |

Git may use transport, credential or hook programs selected by its installation or repository configuration. Agent tools may have their own installation requirements. Provision those according to the selected tool and transport.

Target repository skills specify their own checks. For this repository those include Go, gofmt and golangci-lint. The release workflow uses Bash on its CI runner and a [Go helper](../scripts/release) to generate checksums and publish with Git and `gh`. Installation examples use platform utilities to verify and place a downloaded binary. These tools are needed only for the corresponding checks, build or installation method.

The restricted-`PATH` test exercises release discovery and a configured coder with only native test executables in the search directory, then checks the missing-executable errors. The full Linux suite also drives interrupted PR recovery against local Git with a restricted search path. The macOS and Windows CI jobs run the portable test natively.

### Required GitHub token permissions

If you authenticate `gh` with a **Fine-Grained Personal Access Token**, grant the token access to the target repository with:

- **Contents:** Read and write (branches, pushes)
- **Pull requests:** Read and write (creating and viewing PRs)
- **Issues:** Read and write (listing issues, reading `blockedBy`, managing labels/issues, creating the `agent:<provider>`, `model:<name>`, `effort:<level>` and `automation-stopped` labels when missing)
- **Metadata:** Read-only (granted automatically)

Verify access before running `dumb-factory`:

```sh
gh auth status
gh issue list --repo owner/repo --limit 5
gh pr list --repo owner/repo --limit 5
```

---

## 2. Install or Build

Build or download the binary once, and put it on your `PATH`. Run it later from a clone of the target repository, not from the `dumb-factory` source clone.

### Build from source

Run these commands in the `dumb-factory` source clone:

```sh
cd /path/to/dumb-factory
CGO_ENABLED=0 go install .
```

`go install` writes the binary to `$(go env GOBIN)`, or to `$(go env GOPATH)/bin` if `GOBIN` is not set. Add that directory to `PATH` if `dumb-factory --help` is not found.

### Download a release binary

Download the binary for your OS and architecture from GitHub Releases (`dumb-factory-<version>-<os>-<arch>`). The Windows file name ends in `.exe`. Verify the file against `SHA256SUMS.txt`, and move it to a directory on `PATH`.

- Linux and macOS: run `chmod +x` on the file and rename it to `dumb-factory`.
- Windows: keep the `.exe` extension, for example `dumb-factory.exe`. Do not run `chmod`.

---

## 3. Initial Setup & Configuration File

Default config path: `~/.config/dumb-factory/config.json` (permissions `0600`).

### Option A: Interactive first-run setup

Run `dumb-factory` from the target repository clone without an existing config file. The tool prompts for:
1. GitHub repo (`owner/repo`)
2. Coder binary (e.g. `claude`)
3. Workflow skill path inside the repo (e.g. `.agents/skills/implement-issue/SKILL.md`)
4. Optional required issue label filter (e.g. `agent:ready`)
5. Poll interval in seconds (default `30`)
6. Parallel worker slots (default `1`, integer from `1` through `64`)

Press Enter after each answer, including the last one. Leave the label blank to skip the filter or either numeric answer blank to use its default.

Setup saves `~/.config/dumb-factory/config.json` after all six answers are valid. If input ends early or a required answer is blank, setup exits without writing a file. Run the command again to retry.

### Option B: Create or edit `config.json` manually

```json
{
  "repo": "owner/repo",
  "coder": "claude",
  "workflow_skill": ".agents/skills/implement-issue/SKILL.md",
  "poll_interval": 30,
  "issue_label": "agent:ready",
  "log_dir": "~/.local/state/dumb-factory/logs",
  "slots": 1
}
```

### Configuration reference

| Field | Required | Default | Description |
|---|---|---|---|
| `repo` | Yes | — | Target GitHub repository in `owner/repo` format. |
| `coder` | Yes | — | Coder harness. Either a legacy string with the executable name or path (e.g. `"claude"`), or a nested object — see [Nested `coder` and `reviewer` configuration](#nested-coder-and-reviewer-configuration). |
| `reviewer` | No | omitted (disabled) | Optional automated PR reviewer harness (nested object, same fields as `coder` plus `max_rounds`). Omitted, or with empty `provider` and `binary`, means automated review is disabled. |
| `workflow_skill` | Yes | — | Relative path inside the target repo to the workflow skill file (recommended: `.agents/skills/implement-issue/SKILL.md`). |
| `hold_failed_issues` | No | `false` | Exclude failed issues from automatic discovery until process restart. Always enforced for public and internal tasks. |
| `poll_interval` | No | `30` | Whole seconds between issue polls, PR state checks, and failure backoffs. Setup accepts 1 through 9,223,372,036 or a blank for the default. In `config.json`, omitted or nonpositive values use the default. Both normal startup and `resume` reject values above 9,223,372,036 in `config.json`. |
| `issue_label` | No | `""` | If set, only open issues carrying this label (case-insensitive) are picked. Issues labeled `type:feature` are always skipped. Public and internal repositories additionally require [explicit approval](first-run.md#public-issue-approval). |
| `log_dir` | No | `~/.local/state/dumb-factory/logs` | Directory for private headless coder and reviewer transcripts. The host writes stdout, stderr, invocation metadata and the Codex final output file contents when available. |
| `slots` | No | `1` | Number of issues processed concurrently, from `1` through `64`. Omitted or nonpositive values default to `1`. A value above `64` stops startup with exit code `1` unless a valid `--slots` overrides it for this run. With one slot, headless harness `stderr` is written to the terminal and to the transcript. With more than one slot, it is written only to the transcript in `log_dir`, so output does not interleave. |
| `max_open_issue_prs` | No | `0` | A positive integer enables bounded Ready handoff in continuous mode. The limit counts distinct open issue-linked PRs plus unpublished reservations. Zero or omission keeps workers in their slots through merge waiting. Negative values fail configuration loading. `--once` ignores a valid limit. |
| `coder_timeout` | No | `30` | Time limit in whole minutes for each headless coder run, including review fixes, conflict repairs and OpenSpec archives. Accepts 1 through 1440. Zero or omission uses the default. Other values stop startup and `resume`. A run that reaches the limit is stopped and fails. The setting does not change the 15-minute reviewer limit or the 30-minute ACP limits. |
| `auto_close_features` | No | `false` | Opt-in. When `true`, idle reconciliation closes open `type:feature` issues once they have at least one child task and all child tasks are closed. |
| `auto_close_milestone` | No | `false` | Opt-in. When `true`, idle reconciliation closes open `release/*` Milestones that have at least one closed issue and no open issues. |
| `auto_archive_openspec` | No | `false` | Opt-in. When `true` (together with `auto_close_milestone`), active OpenSpec changes are archived via a pull request produced by `archive_skill` before the Milestone is closed; the Milestone is closed only after that PR is merged. |
| `human_review_logins` | No | `[]` | GitHub user logins of people who review PRs in this repository by hand. Only submitted reviews by these accounts count as [human review times](operations.md#human-review-times). Matching ignores case. Up to 100 logins. A value that is not a GitHub user login, including a `[bot]` account, stops startup and `resume`. Empty or omitted collects no review times. |
| `provider_limits` | No | omitted | Background reads of provider limit windows for the dashboard. See [Provider limit reads](#provider-limit-reads). |
| `archive_skill` | No | `.agents/skills/archive-milestone/SKILL.md` | Relative path inside the target repo to the skill file used to archive OpenSpec changes for a completed Milestone. Empty or whitespace falls back to the default. |

All lifecycle flags default to `false`, so existing `config.json` files keep working unchanged. Example enabling them:

```json
{
  "auto_close_features": true,
  "auto_close_milestone": true,
  "auto_archive_openspec": true,
  "archive_skill": ".agents/skills/archive-milestone/SKILL.md"
}
```

### Provider limit reads

In continuous mode the factory can read the five-hour and weekly limits of a provider in the background and show them on the [dashboard](operations.md#dashboard). Today it can read Claude and Codex, by default when they are coder or reviewer, and [Antigravity](#antigravity-limit-reads) when it is listed. For Claude it runs `claude -p "/usage"` in safe mode without tools or MCP servers. This uses no model turn and needs a claude.ai login; with an API key the command reports no limits. Claude Code may answer with values it cached earlier. Claude runs report the same windows, and a recent reading from a run takes the place of this call. For Codex it starts `codex app-server`, asks for the rate limits of the signed-in account and stops the program. This starts no thread or turn. Every program runs in an empty temporary directory. `--once` and `resume` start no background reads.

```json
{
  "provider_limits": {
    "providers": ["codex"],
    "poll_minutes": 10
  }
}
```

| Field | Default | Description |
|---|---|---|
| `providers` | the configured coder and reviewer providers except Antigravity | Providers to read: `claude`, `codex` or `antigravity` (alias `agy`). An empty list turns background reads off. A provider outside both roles can be listed and gets its row after the first successful read. Antigravity is never read unless it is listed. |
| `poll_minutes` | `10` | Minutes between two reads of one provider, from 5 to 15. |

An unknown provider or an interval out of range stops startup and `resume` with an error. The factory runs the `binary` of the coder if it uses that provider, then that of the reviewer, then the default name. Limits are display only and never pause, resume or delay work. See [limit readings](operations.md#dashboard) for failures and log messages.

#### Antigravity limit reads

Antigravity limits are read only when you list the provider. The list replaces the default, so name every provider that you want to read:

```json
{
  "provider_limits": {
    "providers": ["claude", "codex", "antigravity"]
  }
}
```

**Account risk.** The Antigravity FAQ allows the unmodified CLI in headless mode, but a forum answer of 2026-11-23 calls automated polling of the usage command unsupported and risky on consumer plans. The reads are therefore off unless `providers` lists `antigravity` or `agy`, also when Antigravity is the coder or reviewer. If you list it, you carry the risk to your account.

A read runs `agy usage --json` in an empty temporary directory without input, by default every 10 minutes. It starts no session. Google does not document the JSON; it was checked with `agy` 1.6.4 and a consumer login. The page shows one row for the Gemini quota and one for the Claude and GPT quota.

### Try bounded Ready handoff

For a two-slot trial, set these fields in your existing configuration and start `dumb-factory` from the target clone.

```json
{
  "slots": 2,
  "max_open_issue_prs": 3
}
```

With two Ready PRs waiting and no other PRs or reservations counted, the factory can start one more independent issue. To roll back, stop the factory, remove `max_open_issue_prs` or set it to zero, then restart. See [trial measures and recovery](operations.md#bounded-ready-handoff).

### Archive authorization

Enabling both `auto_close_milestone` and `auto_archive_openspec` authorizes
the archive coder for eligible release milestones. This includes public
and internal repositories. Trust the milestone editors and archive skill
before opting in. The factory uses the milestone description in the prompt.
Leave automatic archiving disabled if you want to handle archives manually.

Close the release tasks and Feature first. An extra open archive issue
would block the milestone. Before each public or internal archive attempt,
including a quota retry, the factory checks the repository identity and
visibility, authenticated write access, matching milestone number, title
and description, open milestone state and absence of open issues. Changes
or incomplete evidence stop that launch. The archive grant never authorizes
issue work, reviews, fixes or conflict repairs.

### Nested `coder` and `reviewer` configuration

`coder` (and the optional `reviewer`) can be written as a nested JSON object instead of a plain string:

```json
{
  "repo": "owner/repo",
  "coder": {
    "provider": "claude",
    "model": "sonnet",
    "effort": "high"
  },
  "reviewer": {
    "provider": "antigravity",
    "model": "gemini-4-neon",
    "effort": "high",
    "skill": ".agents/skills/review-pr/SKILL.md",
    "max_rounds": 3
  },
  "workflow_skill": ".agents/skills/implement-issue/SKILL.md"
}
```

Existing configs with `"coder": "claude"` keep working without migration: the string is parsed as `{"provider": "claude", "binary": "claude"}` (a path such as `"/usr/local/bin/claude"` becomes `binary`, and `provider` is inferred from its file name).

| Field | Applies to | Default | Description |
|---|---|---|---|
| `provider` | `coder`, `reviewer` | inferred from `binary` | Harness provider: `claude`, `antigravity` (alias `agy`), or `codex`. Case-insensitive; `agy` is normalized to `antigravity`. When empty, it is inferred from the file name of `binary`. |
| `binary` | `coder`, `reviewer` | from `provider` | Optional executable name or path override. When omitted, `claude` → `claude`, `antigravity`/`agy` → `agy`, `codex` → `codex`. An explicit `binary` (e.g. `/custom/bin/agy`) always wins, while `provider` still selects CLI flags. |
| `model` | `coder`, `reviewer` | `""` | Optional model passed to the harness CLI. |
| `effort` | `coder`, `reviewer` | `""` | Optional reasoning effort passed to the harness CLI. |
| `transport` | `coder`, `reviewer` | `headless` | Each role selects its own transport. Only Antigravity accepts `acp`. Unsupported selections fail configuration validation before dispatch. |
| `skill` | headless `reviewer` | `.agents/skills/review-pr/SKILL.md` | Relative path inside the target repo to the review skill file. Empty falls back to the default. The coder uses the top-level `workflow_skill` (implementation and review fixes) and `archive_skill` (Milestone archive) instead. |
| `max_rounds` | `reviewer` | `3` | Maximum review/fix rounds before escalating to a human. Values `<= 0` fall back to `3`. |

The `coder` provider is used for issue implementation, review fixes, conflict fixes and Milestone archive runs. An unknown provider fails before any process starts. See the [coder adapters](./architecture.md#coder-harness-adapters) and [reviewer adapters](./architecture.md#reviewer-interface--harness-adapters) for headless invocations and output handling.

For example, `"coder": {"provider": "codex", "model": "gpt-5.4", "effort": "medium"}` runs Codex with `--model gpt-5.4 -c model_reasoning_effort="medium"`. The same options apply independently to a Codex reviewer. Omit either value to leave that option to the CLI. The factory leaves the global Codex configuration unchanged.

#### Opt-in Antigravity ACP coding

In an existing configuration, these role settings select ACP for issue coding and ordinary review fixes, including an authorized resumed fix. The Claude reviewer runs in its own headless process.

```json
{
  "coder": { "provider": "agy", "transport": "acp" },
  "reviewer": { "provider": "claude", "transport": "headless", "max_rounds": 2 }
}
```

The authenticated `agy` executable must support `acp --sandbox --include-default-customizations=false`, ACP version 1, the factory's stdio MCP tool and verifiable `accept-edits`, model and effort settings. Omitted model and effort use the values the harness reports. Qualify the installed version on a disposable issue before opting in. Legacy `"coder": "agy"` and objects without `transport` select headless. Milestone archives, conflict repairs and fixes for failed CI checks use the headless coder. [Coder trial](operations.md#qualify-an-installed-acp-coder) · [Recovery and rollback](operations.md#acp-coder-recovery-and-rollback)

#### Opt-in Antigravity ACP review

In the existing factory configuration, set the following reviewer object. The supervised Linux qualification used `agy` 1.6.1 with the advertised `gemini-4-neon` model family and `high` thought level. Use an authenticated installation accessible to the factory process. The host launches `agy acp --sandbox --include-default-customizations=false` directly, negotiates ACP protocol version 1 and verifies the effective settings before review. The factory supplies the MCP server through its own binary for this attempt. [Native qualification](agy-acp-native-review.md)

```json
{
  "reviewer": {
    "provider": "antigravity",
    "transport": "acp",
    "model": "gemini-4-neon",
    "effort": "high",
    "max_rounds": 3
  }
}
```

Omitting `transport` selects headless review. Omitting the entire reviewer disables automated review. [Recovery and rollback](operations.md#acp-review-recovery-and-rollback)

#### Host-managed commits

Claude, Antigravity and Codex edit the branch prepared by the factory. The obsolete `codex_host_commit` field is ignored, including when set to false. Remove it when updating old configurations. Update custom skills to return the assigned branch, null `prUrl` and an exact `files` array of unstaged, repository-relative edits. Include both paths of a move. On failure return an empty list.

Submit between 1 and 512 distinct repository-relative paths with forward slashes. List regular files and deletions only. The host rejects symlinks, Git metadata, `.ssh`, names starting with `.env` (including `.env.example`), and `.pem` or `.key` files. Keep Git hooks outside the editable checkout. The host refuses an in-tree hooks directory before dispatch and staging. Repositories using in-tree hooks such as Husky need an external trusted hooks directory. External hooks must also treat checkout content as untrusted.

The host creates issue and archive branches and reuses the current branch for review and CI fixes. It checks checkout identity, HEAD, the index and the exact changed paths before committing. Codex retains its workspace-write sandbox. For conflict repair the host starts the merge, stages the accepted paths and commits. The coder needs write access to the conflicted files and to cleanly merged files that differ between the branch and main. The provider sandboxes allow writes in the whole worktree, so the host enforces this scope for every provider before it commits. Do not grant extra access to linked worktree Git metadata.

Set `hold_failed_issues` to true to hold failed issues until restart. The hold applies to failed issue workers in continuous mode, including a PR closed without merge. It does not change archive retries, explicit resume, provider pauses or single-batch behavior. Review retained work before restarting. The hold is local to this process and changes no GitHub labels.

For this repository, live dashboard tests probe loopback independently. Outside CI, an OS permission denial skips only tests requiring live sockets. Run `CI=true go test -race ./...` on a host with loopback before merging. CI treats a denied probe as a failure.

#### Example: Antigravity coder with Claude reviewer

```json
{
  "repo": "owner/repo",
  "coder": { "provider": "agy", "model": "gemini-4-neon", "effort": "high" },
  "reviewer": { "provider": "claude", "model": "opus", "max_rounds": 3 },
  "workflow_skill": ".agents/skills/implement-issue/SKILL.md"
}
```

`agy` runs the implementation with `--mode accept-edits --sandbox`, and `claude` reviews each Draft PR read-only. Both CLIs must be on `PATH` and authenticated. PRs get the `agent:antigravity` label and commits carry `Co-Authored-By: Antigravity <noreply@google.com>`.

### PR labels and commit attribution

`dumb-factory` marks agent-authored work automatically; nothing needs to be configured.

| Coder provider | PR label added by the host | `Co-Authored-By` trailer added by the host |
|---|---|---|
| `claude` | `agent:claude` | `Co-Authored-By: Claude <noreply@anthropic.com>` |
| `antigravity` / `agy` | `agent:antigravity` | `Co-Authored-By: Antigravity <noreply@google.com>` |
| `codex` | `agent:codex` | `Co-Authored-By: Codex <noreply@openai.com>` |

- **Labels:** after opening an issue or archive PR, the host attaches `agent:<provider>`. A missing label is created with a provider color; an existing label is never modified. If labeling fails, a warning is logged and the PR stays open. To pre-create them yourself:
  ```sh
  gh label create "agent:claude"      --repo "$REPO" --color "c5def5" --description "Pull request authored by the claude coding agent"
  gh label create "agent:antigravity" --repo "$REPO" --color "1d76db" --description "Pull request authored by the antigravity coding agent"
  gh label create "agent:codex"       --repo "$REPO" --color "0e8a16" --description "Pull request authored by the codex coding agent"
  ```
- **Coder settings:** New issue and archive PRs also show the model and effort passed to the coder CLI, for example `model:sonnet` and `effort:high`. Aliases stay as supplied. The host skips CLI defaults and unsupported options. Values must start with an ASCII letter or digit and use only ASCII letters, digits or `._:/+-`. The complete label must fit in 50 characters. Each label is applied independently using the same metadata safeguards as the provider label.
- **Label names:** `agent:<provider>` is a PR label for the coder; the reviewer is named in review comments instead. `agent:ready` is mandatory for public and internal issues, optional for private ones. A manual `needs-human-review` hold is preserved. Remove `automation-stopped` only after resolving the reported cause.
- **Trailers:** the host selects the co-author from the effective provider. This includes conflict merges. GitHub displays an avatar only for a recognized email.

> You can maintain separate configs for different repositories and select one via `--config /path/to/config.json`.

---

## 4. Running `dumb-factory`

Run `dumb-factory` from inside a local checkout of the target repository (`cd /path/to/target-repo`), not from the `dumb-factory` source clone. After acquiring the repository lock, the factory resolves the Git worktree root and checks that every effective fetch and push URL for `origin` identifies the configured GitHub `owner/repo`. A missing checkout, missing remote URL, or mismatch exits with code `1` and releases the lock before runtime setup, worktree pruning, or GitHub discovery. Publication still checks the remote before each push.

### CLI flags

| Flag | Default | Description |
|---|---|---|
| `--config <path>` | `~/.config/dumb-factory/config.json` | Override the configuration file path. |
| `--debug` | `false` | Enable verbose `DEBUG` structured logs (fetched issue count, skip reasons, coder CLI arguments). |
| `--slots <n>` | `slots` from config (`1`) | Override the number of parallel worker slots for this run. Accepts integers from `1` through `64`. |
| `--ui <host:port>` | *(off)* | Serve the live dashboard and read-only `/api/status` on exactly this address, for example `127.0.0.1:8080`. Without it no port is opened; the offline `dashboard.html` is always maintained. See [Dashboard](./operations.md#dashboard). |
| `--once` | `false` | Process up to `slots` issues in one batch. Run idle reconciliation after successful discovery unless a signal arrived. The final summary follows cleanup, also after a signal. See [Exit codes](../README.md#exit-codes). |

Invalid arguments (unknown flag, malformed value, `--slots` below `1` or above `64`, a `--ui` value that is not `host:port`) exit with code `2` before the configuration is loaded.

Unknown commands and unexpected arguments such as `dumb-factory --once extra` also exit with code `2` before loading the configuration. The CLI prints usage to stderr.

`dumb-factory resume --pr <number>` continues one interrupted review using an existing configuration. It accepts `--config` and `--debug` before or after `resume`. See [Resume an interrupted review](./operations.md#resume-an-interrupted-review) for admission, foreground execution and exit codes.

`dumb-factory hub --ui <host:port>` serves an overview of all factories of the current user. The address is required, and no other flag is accepted. It reads no configuration file. See [Overview of all factories](./operations.md#overview-of-all-factories).

### Recommended workflow

All commands run in the target repository clone.

1. **First run (one batch):**
   ```sh
   cd /path/to/target-repo
   dumb-factory --once --debug
   ```
   This is a real batch, not a dry run. It processes up to `slots` workable issues. It pushes branches and opens PRs, and it runs enabled review and lifecycle steps. It never merges a PR. A batch with no workable issue can still write to GitHub. Idle conflict repair can push a repaired branch to an open factory PR. Enabled lifecycle options can close Features and Milestones, push an archive branch and open an archive PR.
2. **Continuous loop:**
   ```sh
   dumb-factory
   ```
   The first `Ctrl+C` (`SIGINT`) or `SIGTERM` drains: running agent turns finish and deliver their results, and no new work starts. A second signal stops the agents at once and exits `1`. See [Stopping and resuming](./operations.md#stopping-and-resuming), including service manager settings.
3. **Watch progress (optional):** open `dashboard.html` from the repository's state directory (see [Dashboard](./operations.md#dashboard)), or start the factory with a live view:
   ```sh
   dumb-factory --ui 127.0.0.1:8080   # then browse http://127.0.0.1:8080/ or /api/status
   ```
   The file changes on each recorded transition, not on the 10-second heartbeat. It can look idle while a long harness call runs. If the address is in use, the factory logs `live dashboard not started` and continues with the file only.

---

## 5. Logs & Troubleshooting

### Terminal logs

`dumb-factory` writes structured key-value logs (`log/slog`) to `stdout`. With one slot, it also streams headless harness `stderr` to the terminal. With more than one slot, `stderr` goes only to the transcript. The logs contain:
- Startup summary (`repo`, `coder`, `workflow_skill`, `repo_root`, `poll_interval`, `coder_timeout`, `issue_label`, `log_dir`, `once`, `debug`).
- Issue filtering & blocking reasons (`skipping blocked issue`, `blocked_by=[5]`, `source=body` / `graphql`).
- Periodic `coder still running` heartbeats every 30 seconds while the headless coder executes.
- Completion summary (`status`, `pr_url`, `branch`, `turns`, `cost_usd`, `duration_ms`, `session_id`, `log_file`, `summary`).

### Per-run transcript logs

Every headless coder and reviewer invocation reserves its own private file (`0600`, directory `0700`) at `<log_dir>/<YYYYMMDD-HHMMSS>-<random>-<label>.log` (for example `…-issue-<N>.log` or `…-review-issue-<N>-round-<R>.log`). The random part keeps invocations that share a log directory, label and start second (such as two repositories working on the same issue number) from overwriting each other. The file contains:
- A header with the timestamp, binary, working directory and exact CLI args (never the prompt).
- Raw `stdout` and `stderr`, streamed to disk as they arrive under `--- STDOUT ---` / `--- STDERR ---` markers, so the transcript survives timeouts, crashes and cancellation.
- A footer with the codex output file (when present), the duration and any exit or parse error.

Only a bounded stdout prefix (16 MiB, used for structured parsing) and stderr tail (64 KiB) are kept in memory. A larger final payload fails validation. When the transcript cannot be created or written, `dumb-factory` logs a warning, keeps draining the harness output and continues the run.

### Provider quota pauses

When the configured harness reports a verified usage limit, `dumb-factory` pauses that provider for the whole process. The pause is shared by every slot and role (implementation, review, fix, conflict repair and archive) and never switches to another provider or credential. Only confirmed failures count: model text or a throttled GitHub call that merely mentions a rate limit is ignored. Headless Claude recognizes verified usage limits. Both Antigravity ACP roles recognize an explicit Google RPC quota violation in the correlated prompt error. Headless Antigravity and Codex use the ordinary error path.

**Continuous mode.**
- Each pause event is one log line, `harness quota pause`, with `event`, `provider`, `role`, `reason`, `observed_at` (UTC), and `next_attempt` and `reset_at` when known. `event` is `paused`, `deadline_extended` (a later reset moved the deadline), `probe` (one waiting call was admitted to test recovery) or `recovered` (the probe succeeded). Two slots on the same quota window produce one `paused` line.
- The deadline is the provider's reported reset. Without a credible reset the factory retries after 5 minutes, doubling to a cap of 1 hour.
- At the deadline exactly one call probes. Other callers keep waiting. A failed probe extends the pause, and a successful one releases all waiters on the same provider.
- Headless implementation workers keep their slot, issue claim, branch and worktree with any uncommitted edits. After the pause they recheck that the issue is still open and unclaimed, then continue with an instruction to inspect the existing work first. An interrupted ACP implementation ends its session and retains dirty work for inspection. Review and fix rounds and conflict repairs can resume without spending a round or repair. Archive work rechecks the milestone before resuming.
- New dispatch and idle reconciliation stop while the coder provider is paused (`dispatch paused: coder provider quota`, then `dispatch resumed after quota pause`). PR merge monitoring continues.
- The first `Ctrl+C` or `SIGTERM` ends every wait promptly and runs the normal cleanup without another harness call.
- The pause lives in memory. Restarting `dumb-factory` loses the timer, so the next call simply tests the provider again.

**`--once`.** The batch never waits for the reset. The first verified quota failure marks the provider exhausted, later calls to it (including idle reconciliation) are skipped, other work drains, and the run exits `1`. The last line lists `quota_exhausted=<provider>@<reset>`.

**Privacy.** Events and operator logs contain only the fields above. Raw harness output, prompts and transcript paths stay in the local per-run logs.

**Offline regression.** `go test -race -run TestTwoSlot ./internal/delivery` runs two slots against fake `claude` scripts and a fake clock. It needs no credentials or network, and covers one shared deadline, one probe at a time, a deadline extension, recovery on the same provider and event sanitization.

### Common issues

- **`403 Resource not accessible by personal access token` on `gh issue list`**: add `Issues: Read and write` to your GitHub PAT.
- **`read skill file ...: no such file or directory`**: check `workflow_skill` in `config.json` matches the repo path (e.g. `.agents/skills/implement-issue/SKILL.md`) and that `dumb-factory` is launched inside the target git repository.
- **`no workable open issues`**: run with `--debug` to see why each open issue was skipped (`type:feature`, missing `issue_label`, or `Blocked by #NNN`).
- **`returned several results, the last one was accepted`**: Claude finished background work after its first answer and answered again. This is informational. The transcript contains every result.
- **`returned several results and none was accepted`**: one of the results failed, a turn stayed unfinished, or a result did not belong to the run. The run error names the reason, or the provider pauses if the failure was a usage limit.
- For a headless coder timeout or failure, inspect the transcript at `log_file`. If a large task needs more time, raise `coder_timeout` and restart. For an ACP coder, check the attempt and failure phase in the [run history](operations.md#acp-coder-recovery-and-rollback).
