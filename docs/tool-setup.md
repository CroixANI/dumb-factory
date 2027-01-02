# `dumb-factory` Tool Setup & Configuration Guide

This guide covers how to install, configure, run and troubleshoot `dumb-factory`.
To prepare a target GitHub repository (templates, labels, OpenSpec, skills), see [repo-setup.md](./repo-setup.md). For the repository lock, run history and recovery, see [operations.md](./operations.md). For the dashboard and the hub, see [dashboard.md](./dashboard.md) and [hub.md](./hub.md).

---

## 1. Prerequisites

Ensure the following tools are installed and on `PATH`:

- **Go** 1.21 or later for source builds. Use Go 1.27 to match the release builds and test suite.
- **`git`**
- **`gh` CLI** authenticated (`gh auth status`)
- **Coder CLI** for the configured provider, authenticated and working in headless mode: `claude` (Claude Code), `agy` (Antigravity) or `codex` (OpenAI Codex CLI)
- **Reviewer CLI** (only when `reviewer` is configured), from the same list; it may differ from the coder

### Tested tool versions

The factory depends on the output formats, flags and exit codes of these tools. Release 0.0.13 is verified with the versions below. Other versions may work.

| Tool | Version |
|---|---|
| `git` | 2.56.1 |
| `gh` | 2.106.0 |
| `claude` (Claude Code) | 2.1.346 |
| `codex` (OpenAI Codex CLI) | 0.177.3 |
| `agy` (Antigravity) | 1.6.7 |

At startup the factory runs `<tool> --version` for `git`, `gh` and each distinct configured coder and reviewer binary. It keeps the first line of the output, without control characters and at most 120 characters long. A read that fails or takes more than 5 seconds records `unknown` and does not stop startup. The versions appear in the [startup log](#terminal-logs) and in `tool_versions` in [`state.json`](operations.md#state-snapshot). After a tool update breaks a run, compare them with this table.

### Session variables

[`dumb-factory session record`](operations.md#record-a-session-outside-factories) finds the current session only through a variable that the harness sets for the commands it runs. The maintainer checked these variables on Linux with the versions below. Other versions are not verified.

| Provider | Harness version | Variable | Verified behavior |
|---|---|---|---|
| `claude` | Claude Code 2.1.346 | `CLAUDE_CODE_SESSION_ID` | Names the active log, also after a fork. The root total includes subagent usage. |
| `codex` | codex-cli 0.177.3 | `CODEX_THREAD_ID` | Equals `session_meta.id` of the log, in a root session and in a subagent. A subagent log names its parent thread. |

T3 Code 0.1.18 also sets `T3CODE_THREAD_ID` for its threads. The command does not use it.

### Session skill

The skill [`record-session`](../.agents/skills/record-session/SKILL.md) tells an agent how to choose the provider, the category and the task labels and how to run `dumb-factory session record`. It also covers an orchestrator that records the worktrees of its threads. The operator invokes it in a personal session, with `/record-session` in Claude Code or `$record-session` in Codex. It is not a factory procedure, and the [skill resolution](#skill-resolution) of the factory never selects it.

The `dumb-factory` binary must be on the `PATH` of the session.

| Harness | In this repository | In other projects |
|---|---|---|
| Claude Code | Relative link `.claude/skills/record-session` to `../../.agents/skills/record-session` | Link or copy the folder to `~/.claude/skills/record-session` |
| Codex | Found in `.agents/skills/` | Link or copy the folder to `~/.agents/skills/record-session` |

#### Sandbox permissions

The command writes its records and locks in `dumb-factory/.sessions/` of the [state directory](operations.md#repository-ownership), for example `~/.local/state/dumb-factory/.sessions/` on Linux. It also reads the logs of the provider:

| Provider | Log folders |
|---|---|
| `claude` | `projects/` in `CLAUDE_CONFIG_DIR` or `~/.claude` |
| `codex` | `sessions/` and `archived_sessions/` in `CODEX_HOME` or `~/.codex` |

An orchestrator that records threads of the other harness needs read access to the log folders of that harness too.

If the sandbox of the harness blocks these folders, the command exits with code `1` and names the directory. Nothing is stored. Allow only these folders in the sandbox settings of the harness, not the whole configuration folder. Keep the rules that deny credential files, such as `~/.claude/.credentials.json` and `~/.codex/auth.json`.

| Harness | Write access | Read access |
|---|---|---|
| Claude Code | `sandbox.filesystem.allowWrite` in the settings | `sandbox.filesystem.allowRead` in the settings, if a rule denies a log folder |
| Codex | `writable_roots` in the `[sandbox_workspace_write]` table of `config.toml` | Allowed by default |

Create `dumb-factory/.sessions/` before you allow it. On Linux and macOS, give it and `dumb-factory/` mode `0700`. The command changes the mode of these folders only when it differs, so it needs no write access to `dumb-factory/` itself. On Windows the command does not change folder permissions. The skill never asks the agent to bypass the sandbox.

### Runtime dependencies

The installed factory runs directly on Linux, macOS and Windows. It needs a GitHub clone, Git, authenticated `gh` and the configured headless agent executables. An absolute path also works for an agent installed outside `PATH`. On Windows, point it at an executable that can be launched directly.

The factory starts every program directly with individual arguments and uses no shell. It decodes `gh` JSON in Go. Native ACP launches the factory itself as a stdio MCP server. Git may use transport, credential or hook programs from its own installation or repository configuration. Agent tools may have their own requirements. The factory needs no OpenSpec CLI, Node.js or Go toolchain. Install the build and test tools that the target repository uses, and declare them as [repository commands](#repository-commands).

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
3. Optional skill file path inside the repo (e.g. `.agents/skills/implement-issue/SKILL.md`). Leave it empty to use the [resolved](#skill-resolution) `implement-issue` skill.
4. Optional required issue label filter (e.g. `agent:ready`)
5. Poll interval in seconds (default `30`)
6. Parallel worker slots (default `1`, integer from `1` through `64`)

Leave the label blank to skip the filter, or a numeric answer blank to use its default. Setup saves the file after all six answers are valid. If input ends early or a required answer is blank, setup exits without writing a file. Run the command again to retry.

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
| `workflow_skill` | No | omitted | Relative path inside the target repo to the `implement-issue` skill. Empty or whitespace means no configured path. See [Skill resolution](#skill-resolution). Setup accepts an empty answer and leaves the field out of the saved file. |
| `hold_failed_issues` | No | `false` | Exclude issues that failed after an agent launch from automatic discovery until process restart. Always enforced for public and internal tasks. See [failed issues](#failed-issues). |
| `poll_interval` | No | `30` | Whole seconds between issue polls, PR state checks and failure backoffs. Omitted or nonpositive values use the default. The maximum is 9,223,372,036. Startup, `resume` and setup reject larger values. |
| `issue_label` | No | `""` | If set, only open issues carrying this label (case-insensitive) are picked. Issues labeled `type:feature` are always skipped. Public and internal repositories additionally require [explicit approval](first-run.md#public-issue-approval). |
| `log_dir` | No | `~/.local/state/dumb-factory/logs` | Directory for private headless coder and reviewer transcripts. The host writes stdout, stderr, invocation metadata and the Codex final output file contents when available. |
| `slots` | No | `1` | Number of issues processed concurrently, from `1` through `64`. Omitted or nonpositive values default to `1`. A value above `64` stops startup with exit code `1` unless a valid `--slots` overrides it. With more than one slot, headless `stderr` goes only to the transcript (see [Terminal logs](#terminal-logs)). |
| `max_open_issue_prs` | No | `0` | A positive integer enables bounded Ready handoff in continuous mode. The limit counts distinct open issue-linked PRs plus unpublished reservations. Zero or omission keeps each PR in its slot until merge or closure, also [after a restart](operations.md#ready-prs-and-slots). Negative values fail configuration loading. `--once` ignores a valid limit. |
| `coder_timeout` | No | `30` | Time limit in whole minutes for each headless coder run, including review fixes, conflict repairs and OpenSpec archives. Accepts 1 through 1440. Zero or omission uses the default. Other values stop startup and `resume`. A run that reaches the limit is stopped and fails. It does not change the 15-minute reviewer limit or the 30-minute ACP limits. |
| `auto_close_features` | No | `false` | Opt-in. When `true`, idle reconciliation closes open `type:feature` issues once they have at least one child task and all child tasks are closed. |
| `auto_close_milestone` | No | `false` | Opt-in. When `true`, idle reconciliation closes open `release/*` Milestones that have at least one closed issue and no open issues. |
| `auto_archive_openspec` | No | `false` | Opt-in. When `true` (together with `auto_close_milestone`), active OpenSpec changes are archived via a pull request produced by `archive_skill` before the Milestone is closed; the Milestone is closed only after that PR is merged. |
| `compare_archive_plans` | No | `false` | Opt-in. With archiving enabled, compares each new archive commit with a plan computed in Go and records the outcome. It does not change delivery. See [Archive plan comparison](operations.md#archive-plan-comparison). |
| `human_review_logins` | No | `[]` | GitHub logins of people who review PRs by hand. Only their submitted reviews count as [human review times](operations.md#human-review-times). Matching ignores case. Up to 100 logins. A value that is not a GitHub user login, including a `[bot]` account, stops startup and `resume`. Empty or omitted collects no review times. |
| `provider_limits` | No | omitted | Background reads of provider limit windows for the dashboard. See [Provider limit reads](#provider-limit-reads). |
| `archive_skill` | No | omitted | Relative path inside the target repo to the `archive-milestone` skill, used for Milestone and Feature archives. Empty or whitespace means no configured path. See [Skill resolution](#skill-resolution). |
| `repository` | No | omitted | Setup commands and checks of the target repository, run on the host. Omitted, the factory runs no host commands. See [Repository commands](#repository-commands). |
| `coder_label_pairs` | No | omitted (labels ignored) | Approved coder model and effort pairs that `model:<name>` and `effort:<level>` issue labels can select. See [Coder settings per issue](#coder-settings-per-issue). |

All lifecycle flags default to `false`, so existing `config.json` files keep working unchanged. Example enabling them:

```json
{
  "auto_close_features": true,
  "auto_close_milestone": true,
  "auto_archive_openspec": true,
  "archive_skill": ".agents/skills/archive-milestone/SKILL.md"
}
```

### Skill resolution

Each coder and reviewer prompt starts with the skill of its role: `implement-issue` for issue work and CI repairs, `fix-review` for review fixes, `resolve-conflict` for conflict repairs of issue work, `review-pr` for reviews and `archive-milestone` for Milestone and Feature archives. A conflict or CI repair of an archive pull request starts with `archive-milestone`. The host reads the skill from the main checkout and takes the first match:

1. The configured path: `workflow_skill`, `reviewer.skill` or `archive_skill`.
2. `.dumb-factory/skills/<name>.md`.
3. `.agents/skills/<name>/SKILL.md`.
4. The skill built into the binary.

A configured path that is missing, a selected file that is empty or unreadable, and a path outside the repository stop that step before its harness starts. The error names the path. The log line `skill resolved` names the skill and its source (`explicit`, `override`, `legacy` or `embedded`). The factory writes no skill files. Issue work resolves `implement-issue`, `resolve-conflict` and, with a reviewer, `fix-review` before the coder starts. A repair of a published pull request resolves its skills again before it prepares a worktree. Reviews and archives resolve their skill only when they run.

The built-in skills need no OpenSpec. Only `archive-milestone` works with OpenSpec changes, and it runs only for an [archive](#archive-authorization) that you enable. To change a procedure for one repository, commit `.dumb-factory/skills/<name>.md` on its main branch. Skills are read from the main checkout, so a pull request cannot change the instructions of its own review.

### Repository commands

The optional `repository` block declares how to prepare a worktree of the target repository and how to check a change in it. This complete configuration is for a Node.js repository. It uses the built-in skills, so the repository needs no factory files.

```json
{
  "repo": "owner/web-app",
  "coder": { "provider": "claude", "model": "sonnet", "effort": "high" },
  "reviewer": { "provider": "codex", "max_rounds": 2 },
  "issue_label": "agent:ready",
  "slots": 2,
  "repository": {
    "setup_commands": [["npm", "ci"]],
    "checks": [
      { "name": "lint", "run": ["npm", "run", "lint"] },
      { "name": "test", "run": ["npm", "test"] },
      { "name": "build", "run": ["npm", "run", "build"] }
    ],
    "check_timeout": 900
  }
}
```

| Field | Default | Description |
|---|---|---|
| `setup_commands` | `[]` | Argument arrays that run in order in each new worktree of issue work, before the first agent or check starts there. |
| `checks` | `[]` | Objects with a unique `name` and an argument array `run`. The host runs them in order before it publishes or pushes issue work. |
| `check_timeout` | `600` | Time limit in whole seconds for each setup command and each check, from 1 through 86400. Zero or omission uses the default. |

The host starts the first element of each array as the program and passes the others as its arguments, without a shell. `["npm test"]` is one program named `npm test`. Shell syntax such as `&&`, `|` or `$VAR` has no meaning.

Startup, `resume` and `archive` stop with exit code `1` and an error that names the field when:

- an argument array is empty or its program is empty;
- a check name is empty or repeats an earlier name;
- `check_timeout` is negative, fractional or above 86400;
- a check program is `git` or `gh`, compared by the name after the last `/` or `\`, ignoring letter case and a final `.exe`, so `/usr/bin/git` and `Git.exe` are refused too;
- a check program contains whitespace, a control character, a comma, a parenthesis or `*`;
- the configuration file declares a command and lies inside a linked worktree of the repository. See [Command source](operations.md#command-source).

Without checks, the startup log says `no repository checks declared; the Claude coder has no build commands`. With checks, it says `repository checks declared` with the `checks` and the `coder_programs`. For what happens during a run, see [Repository commands at run time](operations.md#repository-commands-at-run-time).

#### Coder permissions

The prompt for issue implementation lists each check by name and command, so a custom skill need not repeat them. The Claude coder receives one `Bash(<program> *)` rule for the program of each check, in addition to the file tools and Git inspection. The example above adds `Bash(npm *)`. The Claude coder has no other build tool. Before 0.0.12 the built-in list allowed `go`, `gofmt` and `golangci-lint`. A Go repository now declares them as checks. Codex and headless Antigravity run commands within their own sandboxes. An ACP coder runs no commands, so only the host runs its checks.

A rule allows the program with any arguments. A launcher can start other programs, including `git` and `gh`: for example `env`, `sh`, `npx`, `make`, or `npm` through `npm exec` and package scripts. Declaring a launcher widens the coder's access. The factory accepts it, and the choice is yours. The denied Git commands stay denied for direct calls. These rules are not a sandbox or a security boundary. Setup commands and checks run the repository's own code with your account, as the agent does.

### Coder settings per issue

Maintainers can choose a coder model and effort for each issue with the labels `model:<name>` and `effort:<level>`. Label handling is off until `coder_label_pairs` lists the pairs that labels may select for the configured coder provider:

```json
{
  "repo": "owner/web-app",
  "coder": { "provider": "claude", "model": "sonnet", "effort": "high" },
  "coder_label_pairs": [
    { "model": "sonnet", "effort": "high" },
    { "model": "sonnet", "effort": "medium" },
    { "model": "opus", "effort": "high" },
    { "model": "haiku", "effort": "low" }
  ]
}
```

- A label replaces only its own field. With the configuration above, `effort:medium` selects `sonnet` with `medium`, and `model:opus` selects `opus` with `high`. `model:haiku` alone selects `haiku` with `high`, which is not listed, so the issue needs both `model:haiku` and `effort:low`.
- A pair without `model` or `effort` allows that field to stay unset, so the CLI uses its own default. A label cannot clear a field, so such a pair applies when the `coder` object omits that field.
- Prefixes and values match without regard to letter case. The CLI receives the value as written in `coder_label_pairs`. Other labels have no effect.
- An issue without either label uses the configured coder settings, even when that pair is not listed.
- After a [coder change](operations.md#change-the-agents) the labels combine with the current coder settings. They apply only while the coder keeps the provider of the startup file. With another provider a labelled issue is skipped with the same warning.
- The host checks the labels before dispatch. An issue with two different values for one field, an empty or unknown value, or a resulting pair that is not listed is skipped with the warning `skipping issue with invalid coder labels`, which names the issue and the field. Other issues continue. A corrected label takes effect at a later poll.
- The settings stay with the assignment through retries, quota pauses, review fixes and conflict repairs, even if the labels change. A new assignment reads the labels again. The provider, binary, skills, reviewer, archive coder and other slots keep their own settings.
- The log line `assigned coder settings` names the model and effort. Run history and the dashboard show them for each attempt and mark an omitted value as the CLI default.

Each entry needs `model`, `effort` or both, must not repeat another entry, and must form a valid label: an ASCII letter or digit first, then ASCII letters, digits or `._:/+-`, at most 50 characters with the prefix. An invalid entry, two values that differ only in letter case or an empty list stop startup, `resume` and `archive`. To assign labels while you plan tasks, see [Model and effort labels](repo-setup.md#model-and-effort-labels).

### Provider limit reads

In continuous mode the factory can read the five-hour and weekly limits of a provider in the background and show them on the [dashboard](dashboard.md). It reads Claude and Codex by default when they are coder or reviewer, and Antigravity only when you list it. `--once` and `resume` start no background reads.

- **Claude:** `claude -p "/usage"` in safe mode without tools or MCP servers. It uses no model turn and needs a claude.ai login. With an API key the command reports no limits. Claude Code may answer with cached values. Recent readings from Claude runs replace this call.
- **Codex:** starts `codex app-server`, asks for the rate limits of the signed-in account and stops the program. It starts no thread or turn.
- **Antigravity:** `agy usage --json`, see [below](#antigravity-limit-reads).

Every program runs in an empty temporary directory and for at most 30 seconds.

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
| `providers` | the configured coder and reviewer providers except Antigravity | Providers to read: `claude`, `codex` or `antigravity` (alias `agy`). An empty list turns reads off. A provider outside both roles can be listed and gets its row after the first successful read. |
| `poll_minutes` | `10` | Minutes between two reads of one provider, from 5 to 15. |

An unknown provider or an interval out of range stops startup and `resume`. Limits are display only and never pause, resume or delay work.

A failed read keeps the last reading and doubles the interval of that provider, up to two hours. The log reports the first failure (`provider limits were not read, retrying in the background`) and the recovery (`provider limits are read again`) with a reason:

| Reason | Meaning and fix |
|---|---|
| `not_installed` | The program is not found. |
| `not_signed_in` | Sign in: `codex login`, or run `agy` without arguments. A restart reads again at once. |
| `unsupported` | No such request or no known window. For Claude, check the claude.ai login with `claude auth status` and sign in with `claude auth login`. An API key also reads `unsupported`. |
| `timeout`, `malformed`, `error` | The read failed. It backs off like any failure. |
| `model_used` | The read reported a model turn or a cost. The factory records nothing, logs one warning and does not read that provider again before a restart. |

#### Antigravity limit reads

Antigravity limits are read only when you list the provider. The list replaces the default, so name every provider that you want to read:

```json
{
  "provider_limits": {
    "providers": ["claude", "codex", "antigravity"]
  }
}
```

**Account risk.** The Antigravity FAQ allows the unmodified CLI in headless mode, but a forum answer of 2026-11-23 calls automated polling of the usage command unsupported and risky on consumer plans. If you list `antigravity` or `agy`, you carry the risk to your account.

A read runs `agy usage --json` without input and starts no session. Google does not document the JSON. It was checked with `agy` 1.6.4 and a consumer login. The page shows one row for the Gemini quota and one for the Claude and GPT quota.

### Bounded Ready handoff

Set `slots` to `2` and `max_open_issue_prs` to `3` in your existing configuration, then start `dumb-factory` from the target clone. To roll back, stop the factory, remove `max_open_issue_prs` or set it to zero, then restart. See [trial measures and recovery](operations.md#bounded-ready-handoff).

### Archive authorization

Enabling both `auto_close_milestone` and `auto_archive_openspec` authorizes the archive coder for eligible release milestones, including in public and internal repositories. The factory puts the milestone description in the prompt, so trust the milestone editors and the archive skill before you opt in. Leave archiving off to handle archives by hand.

Close the release tasks and Feature first, because an open archive issue blocks the milestone. Before each public or internal archive attempt, including a quota retry, the factory checks the repository identity and visibility, write access, the milestone number, title, description and open state, and that no issue is open. A change or incomplete evidence stops that launch. The grant never covers issue work, reviews, fixes or conflict repairs.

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
| `transport` | `coder`, `reviewer` | `headless` | Each role selects its own transport. Only Antigravity accepts `acp`. Only a Codex `reviewer` accepts `app-server`. Unsupported selections fail configuration validation before dispatch. |
| `skill` | headless and `app-server` `reviewer` | omitted | Relative path inside the target repo to the `review-pr` skill. Empty means no configured path. See [Skill resolution](#skill-resolution). |
| `max_rounds` | `reviewer` | `3` | Maximum review/fix rounds before escalating to a human. Values `<= 0` fall back to `3`. |

The `coder` provider is used for issue implementation, review fixes, conflict fixes and Milestone archive runs. An unknown provider fails before any process starts. See the [coder adapters](./architecture.md#coder-harness-adapters) and [reviewer adapters](./architecture.md#reviewer-interface--harness-adapters) for headless invocations and output handling.

For example, `"coder": {"provider": "codex", "model": "gpt-5.4", "effort": "medium"}` runs Codex with `--model gpt-5.4 -c model_reasoning_effort="medium"`. The same options apply independently to a Codex reviewer. Omit either value to leave that option to the CLI. The factory leaves the global Codex configuration unchanged.

#### Opt-in Antigravity ACP coding

These role settings select ACP for issue coding and ordinary review fixes, including an authorized resumed fix. The Claude reviewer runs headless in its own process.

```json
{
  "coder": { "provider": "agy", "transport": "acp" },
  "reviewer": { "provider": "claude", "transport": "headless", "max_rounds": 2 }
}
```

The authenticated `agy` executable must support `acp --sandbox --include-default-customizations=false`, ACP version 1, the factory's stdio MCP tool and verifiable `accept-edits`, model and effort settings. Omitted model and effort use the values the harness reports. Qualify the installed version on a disposable issue before you opt in. Legacy `"coder": "agy"` and objects without `transport` select headless. Milestone archives, conflict repairs and CI fixes always use the headless coder. See the [coder trial](operations.md#qualify-an-installed-acp-coder) and [recovery and rollback](operations.md#acp-coder-recovery-and-rollback).

#### Opt-in Antigravity ACP review

Set this reviewer object. The host launches `agy acp --sandbox --include-default-customizations=false` directly, negotiates ACP version 1 and verifies the effective settings before review. The supervised Linux qualification used `agy` 1.6.1 with `gemini-4-neon` and `high` thought level ([results](agy-acp-native-review.md)).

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

Omitting `transport` selects headless review. Omitting the reviewer disables automated review. See [recovery and rollback](operations.md#acp-review-recovery-and-rollback).

#### Opt-in Codex App Server review

Add these fields to a configuration that already sets `repo`. Each review then runs as a Codex App Server attempt. The coder keeps its own transport, here headless Claude.

```json
{
  "coder": { "provider": "claude" },
  "reviewer": {
    "provider": "codex",
    "transport": "app-server",
    "effort": "high",
    "max_rounds": 3
  }
}
```

The example omits `model`, so the reviewer uses the CLI default. If you set `model`, use a model that your Codex CLI offers. The server must confirm exactly that model, or the attempt stops.

Only a Codex reviewer accepts `app-server`. App Server coding is planned, so a coder with `app-server` fails validation. A reviewer of another provider with `app-server` also fails. Validation applies at startup, in `resume` and in `switch` and `reload`. Legacy `"reviewer": "codex"` and objects without `transport` select headless review. A headless or ACP coder makes the review fixes.

For each review attempt the host starts `codex` with `-c` overrides and `app-server` directly in the PR worktree. It uses one ephemeral thread and one turn. The assignment holds the [review skill](#skill-resolution), pinned to the reviewed head and merge base. The reviewer returns its verdict only through the attempt's `submit_review` tool. Each attempt, startup included, has the 15-minute reviewer limit. A failed or timed-out attempt never falls back to headless review. After a completed turn, the server has 10 seconds to exit before the host stops it. Otherwise it has 2 seconds.

Sign in to the Codex CLI before you start the factory. The host does not check the sign-in. It uses the existing login and copies no credentials.

The host checks these settings before it sends the assignment. Any mismatch stops the attempt:

- **Version.** The server reports Codex CLI 0.177.3 during initialization. Other versions are refused.
- **No other MCP servers.** The host reads `config.toml` in `CODEX_HOME` (default `~/.codex`), `/etc/codex/config.toml` and `/etc/codex/managed_config.toml` outside Windows, and `.codex/config.toml` in the worktree and each parent directory. It refuses the attempt if one of these files contains `mcp_servers` or a `\u` or `\U` escape, is not a regular file or is larger than 1 MiB. A `.codex` directory or project `config.toml` that is a symbolic link is also refused. `CODEX_HOME` must be an absolute path.
- **Session settings.** The overrides register only the attempt's submission server, approve its `submit_review` tool in advance and disable notifications, web search, history persistence, apps, hooks, multi-agent and plugins.
- **Effective thread.** The server confirms the worktree, a read-only sandbox without network access, approval policy `never` and the requested model and effort. Omitted model and effort use the values that the server reports. Its MCP inventory lists only the attempt's server with `submit_review`.

Qualify the installed CLI with the [supervised review trial](operations.md#qualify-a-codex-app-server-reviewer) before you opt in. See [recovery and rollback](operations.md#app-server-review-recovery-and-rollback).

#### Host-managed commits

Claude, Antigravity and Codex edit the branch that the factory prepared. The obsolete `codex_host_commit` field is ignored, so remove it from old configurations. A custom skill must return the assigned branch, a null `prUrl` and an exact `files` array of unstaged, repository-relative edits (include both paths of a move, and return an empty list on failure).

- Submit 1 to 512 distinct paths with forward slashes. List regular files and deletions only. The host rejects symlinks, Git metadata, `.ssh`, names that start with `.env` (including `.env.example`) and `.pem` or `.key` files.
- Keep Git hooks outside the editable checkout. The host refuses an in-tree hooks directory before dispatch and staging. Repositories that use in-tree hooks such as Husky need an external trusted hooks directory, and external hooks must treat checkout content as untrusted.
- The host creates issue and archive branches and reuses the current branch for review and CI fixes. Before it commits, it checks the checkout identity, HEAD, the index and the exact changed paths. For a conflict repair the host starts the merge, stages the accepted paths and commits. The coder needs write access to the conflicted files and to cleanly merged files that differ between the branch and main. The provider sandboxes allow writes in the whole worktree, so the host enforces this scope for every provider. Do not grant extra access to linked worktree Git metadata.

#### Failed issues

Set `hold_failed_issues` to `true` to hold failed issues until restart. The hold applies in continuous mode to issue workers that fail after an agent launch, including a PR closed without merge. It does not change archive retries, explicit resume, provider pauses or single-batch behavior. It is local to this process and changes no GitHub labels. Review retained work before you restart.

A worker can fail before its first agent starts, for example when the workflow skill file is missing, the worktree cannot be prepared or the coder binary does not start. In continuous mode, its issue then waits for `poll_interval` instead of being held, also in public and internal repositories, and the log records a warning. After three such failures in a row across all issues, the factory stops dispatching new issues and logs one `dispatch stopped until restart` error with the last cause. A successful agent launch before the third failure resets the count. Active workers, Ready PR observation, repairs and idle reconciliation continue. Fix the cause and restart the factory.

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
| `--ui <host:port>` | *(off)* | Serve the live dashboard and read-only `/api/status` on exactly this address, for example `127.0.0.1:8080`. Without it no port is opened; the offline `dashboard.html` is always maintained. See [Dashboard](./dashboard.md). |
| `--once` | `false` | Process up to `slots` issues in one batch. Run idle reconciliation after successful discovery unless a signal arrived. The final summary follows cleanup, also after a signal. See [Exit codes](../README.md#exit-codes). |

Invalid arguments (unknown flag, malformed value, `--slots` below `1` or above `64`, a `--ui` value that is not `host:port`) exit with code `2` before the configuration is loaded.

Unknown commands and unexpected arguments such as `dumb-factory --once extra` also exit with code `2` before loading the configuration. The CLI prints usage to stderr.

`dumb-factory resume --pr <number>` continues one interrupted review using an existing configuration. It accepts `--config` and `--debug` before or after `resume`. See [Resume an interrupted review](./operations.md#resume-an-interrupted-review) for admission, foreground execution and exit codes.

`dumb-factory archive --feature <number> [--change <name>]...` opens one archive PR for a completed Feature using an existing configuration. It accepts `--config` and `--debug` before or after `archive`. See [Archive a completed Feature](./operations.md#archive-a-completed-feature).

`dumb-factory hub --ui <host:port>` serves an overview of all factories of the current user. The address is required. It also accepts [`--time-zone` and `--quiet-hours`](./statistics.md#schedule) and no other flag. It reads no configuration file. See [Overview of all factories](./hub.md).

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
   The first `Ctrl+C` (`SIGINT`) or `SIGTERM` drains: running agent turns finish and deliver their results, and no new work starts. A second signal while they run stops the agents at once, and the factory exits `1`. See [Stopping and resuming](./operations.md#stopping-and-resuming), including service manager settings.
3. **Watch progress (optional):** open `dashboard.html` from the repository's state directory (see [Dashboard](./dashboard.md)), or start the factory with a live view:
   ```sh
   dumb-factory --ui 127.0.0.1:8080   # then browse http://127.0.0.1:8080/ or /api/status
   ```
   The file changes on each recorded transition, not on the 10-second heartbeat. It can look idle while a long harness call runs. If the address is in use, the factory logs `live dashboard not started` and continues with the file only.

---

## 5. Logs & Troubleshooting

### Terminal logs

`dumb-factory` writes structured key-value logs (`log/slog`) to `stdout`. With one slot, it also streams headless harness `stderr` to the terminal. With more than one slot, `stderr` goes only to the transcript. The logs contain the startup summary (`repo`, `coder`, `workflow_skill`, `repo_root`, `poll_interval`, `coder_timeout`, `issue_label`, `log_dir`, `once`, `debug`, and one `versions.<tool>` field per [tool version](#tested-tool-versions), for example `versions.git="git version 2.56.1"`), one `worker binding` line per enabled role (`implement` and `conflict` always, `review` and `fix` with a reviewer, `archive` with `auto_archive_openspec` and `auto_close_milestone`; fields `role`, `provider`, `binary`, `model`, `effort`, `skill`, `skill_path`, `read_only`; `skill_path` is empty when no explicit path is configured), the declared [repository checks](#repository-commands), the reasons why issues were skipped or blocked, a `coder still running` heartbeat every 30 seconds, and a completion summary (`status`, `pr_url`, `branch`, `turns`, `cost_usd`, `duration_ms`, `session_id`, `log_file`, `summary`).

### Per-run transcript logs

Every headless coder and reviewer invocation writes a private file (`0600`, directory `0700`) at `<log_dir>/<YYYYMMDD-HHMMSS>-<random>-<label>.log`, for example `…-issue-<N>.log` or `…-review-issue-<N>-round-<R>.log`. The random part keeps two repositories that work on the same issue number from overwriting each other. The file holds a header (timestamp, binary, working directory and exact CLI args, never the prompt), the raw `stdout` and `stderr` streamed to disk as they arrive under `--- STDOUT ---` and `--- STDERR ---` markers, and a footer with the Codex output file when present, the duration and any exit or parse error. The transcript survives timeouts, crashes and cancellation.

Memory keeps only a bounded stdout prefix (16 MiB, used for parsing) and a stderr tail (64 KiB). A larger final payload fails validation. If the transcript cannot be written, the factory logs a warning and continues the run.

### Provider quota pauses

When the configured harness reports a verified usage limit, `dumb-factory` pauses that provider for the whole process. Every slot and role (implementation, review, fix, conflict repair and archive) shares the pause. The factory never switches to another provider or credential by itself. You can [change the coder or the reviewer](operations.md#change-the-agents) during a pause. Only confirmed failures count. Model text or a throttled GitHub call that merely mentions a rate limit is ignored. Headless Claude, headless Antigravity and both Antigravity ACP roles recognize verified usage limits. For headless Antigravity this is a non-zero exit whose last stderr line is `AGY_ERROR` with `error_code` 429 and `status` `RESOURCE_EXHAUSTED`. For ACP it is an explicit Google RPC quota violation. Headless Codex uses the ordinary error path.

**Continuous mode.**
- Each pause event is one log line, `harness quota pause`, with `event`, `provider`, `role`, `reason`, `observed_at` (UTC), and `next_attempt` and `reset_at` when known. `event` is `paused`, `deadline_extended`, `probe` (one waiting call tests recovery) or `recovered`. Two slots on the same quota window produce one `paused` line.
- The deadline is the provider's reported reset. For headless Antigravity it comes from `Resets in <duration>` in the error message. Without a credible reset the factory retries after 5 minutes, doubling up to 1 hour. At the deadline exactly one call probes. A failed probe extends the pause. A successful one releases all waiters.
- Headless implementation workers keep their slot, issue claim, branch and worktree. After each pause they recheck that the issue is still open and unclaimed.
- When a quota pause interrupts a headless implementation, review fix or archive run, the retry prompt includes the verified branch, starting and current commit IDs, ahead count and a bounded list of changed paths. The factory refuses to launch the retry if the retained checkout, branch, HEAD or Git index no longer matches the original edit session. A review fix also requires the local HEAD to match the verified published PR head. An archive retry uses the assigned branch and the refreshed change list after rechecking milestone eligibility and looking for an existing archive PR.
- An interrupted ACP turn ends its session. Edits that it left stay for inspection, and [no coder continues them](operations.md#interrupted-work). Without such edits the step continues in a fresh session. Review and fix rounds, conflict repairs and CI repairs resume without spending another round, repair or attempt.
- New dispatch and idle reconciliation stop while the coder provider is paused (`dispatch paused: coder provider quota`, then `dispatch resumed after quota pause`). PR merge monitoring continues.
- The pause lives in memory. A restart loses the timer, and the next call tests the provider again.

**`--once`.** The batch never waits for the reset. The first verified quota failure marks the provider exhausted, later calls to it (including idle reconciliation) are skipped, other work drains, and the run exits `1`. The last line lists `quota_exhausted=<provider>@<reset>`. A Ready PR that a repair returned to Draft gets a comment with the reason and `automation-stopped`.

Events and logs contain only the fields above. Raw harness output, prompts and transcript paths stay in the local per-run logs. The offline regression `go test -race -run TestTwoSlot ./internal/delivery` runs two slots against fake `claude` scripts and a fake clock. It needs no credentials or network.

### Common issues

- **`403 Resource not accessible by personal access token` on `gh issue list`**: add `Issues: Read and write` to your GitHub PAT.
- **`resolve skill <name> from <path>: ...`**: the error names the skill and the path. Check that the configured `workflow_skill`, `reviewer.skill` or `archive_skill` exists inside the target repository, and that an override in `.dumb-factory/skills/` or `.agents/skills/` is not empty. See [Skill resolution](#skill-resolution).
- **`configuration with repository commands is inside a linked worktree`**: move the configuration file to the main checkout or outside the repository. See [Command source](operations.md#command-source).
- **`skipping issue with invalid coder labels`**: correct the `model:` or `effort:` label that the error names, or add the pair to `coder_label_pairs`. See [Coder settings per issue](#coder-settings-per-issue).
- **`no workable open issues`**: run with `--debug` to see why each open issue was skipped (`type:feature`, missing `issue_label`, or `Blocked by #NNN`).
- **`returned several results, the last one was accepted`**: Claude finished background work after its first answer and answered again. This is informational. The transcript contains every result.
- **`returned several results and none was accepted`**: one of the results failed, a turn stayed unfinished, or a result did not belong to the run. The run error names the reason, or the provider pauses if the failure was a usage limit.
- For a headless coder timeout or failure, inspect the transcript at `log_file`. If a large task needs more time, raise `coder_timeout` and restart. For an ACP coder, check the attempt and failure phase in the [run history](operations.md#acp-coder-recovery-and-rollback).
