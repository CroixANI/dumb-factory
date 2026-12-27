# Design

## Context

Each factory writes `<state>/dumb-factory/<owner>/<repo>/state.json` atomically on every transition and every 10 seconds. The file holds the slots, waiting PRs, provider availability, process status, heartbeat and the bound dashboard address. `dashboard.html` next to it is a complete offline report. The live dashboard requests only the relative addresses `api/status` and `./`.

The visual reference is the artboard "Cloud home — all repositories" of the [design canvas](https://claude.ai/artifact/AiNtnaTwCKrDt6puYzMJic). The decisions here take precedence over it.

## Goals / Non-Goals

**Goals:** keep one factory per repository with isolated data. Show stopped and crashed factories too. Leave factories unaffected by the hub. Keep the model of the fleet independent of any output, so that a second output can be added.

**Non-Goals:** starting, stopping or configuring factories. Factories of other OS users, containers or machines. Authentication. Provider limits per repository or per account.

## Decisions

### A separate process that reads files

The hub only reads the state directory. The alternatives were:

- **Factories push events to a hub.** This needs an address, retries and recovery after a hub restart, and stopped factories would still have to be read from files.
- **One factory serves the page for all.** The page would move or disappear when that factory stops.

The hub needs no repository, configuration file, `git` or `gh`. It takes no repository lock, because even a short probe could make a starting factory fail.

### One neutral model, separate outputs

| Package | Responsibility |
| --- | --- |
| `internal/fleet` | Scan the state directory and build an immutable `fleet.Snapshot`. No HTTP, HTML or wire format. |
| `internal/hub` | Local output: overview page, its JSON and repository dashboards. |
| `internal/panel` | Page parts that the overview shares with the repository dashboard. No page of its own. |

The root starts the reader and passes each new snapshot to every configured output through one small interface. An output owns its own format and never imports another output. The change `cloud-publishing` adds the second output. The local JSON is private to the embedded page and may change in any release, while a remote contract needs versions. Sharing one structure would tie them together.

### Polling

The reader checks the state directory every 2 seconds and decodes only files whose size or modification time changed. The standard library has no portable file notification. The reader opens files so that a factory on Windows can replace them meanwhile. After one failed read it keeps the last values until the next check. When that check fails too, the values become unknown. The page polls every 5 seconds like the repository dashboard.

A directory counts as a repository only when its `state.json` names the same `<owner>/<repo>`. The state directory also holds logs and backups, which are skipped. A file that is present but unreadable or has an unsupported schema version stays visible as a row with unknown values.

### Factory state

| Shown | Condition |
| --- | --- |
| `active` | Status is `running` and the heartbeat is at most 60 seconds old |
| `stopped` | Status is `stopped`. The last heartbeat is the stop time. |
| `no signal` | Status is `running` and the heartbeat is older or lies in the future |

The PID is not checked: it can be reused. The state is recomputed on every scan, because a crashed factory changes no file.

### Slots and waiting

Squares show configured slots only. A slot is `waiting` when its provider is paused or it waits for a merge, `working` when it is busy otherwise, and `free` when it is idle. A PR that released its slot is not a square. It appears as `+N PR` next to them, because counting it as a slot would exceed the capacity.

A repository needs attention when it has no signal, a waiting slot, a waiting PR or a paused provider. A pause ends with its process, so the last pause of a stopped factory does not count and its paused slots are not waiting.

### Provider limits once per provider

Every factory stores its provider limit readings in `limits.json`. Factories of one user normally share the provider accounts, so the same limits would repeat in every row. The overview shows them once, in a block above the repositories. For each provider the hub takes the newest reading of all repositories, including stopped ones, and ignores readings dated in the future. The factory replaces all model groups of a provider together, so the hub never mixes groups of two readings. A reading older than 30 minutes is marked as stale, like in the repository dashboard.

### Today is the current UTC day

The overview uses the UTC day, like the stored daily aggregates and the Today block of the repository dashboard. Both pages then show the same numbers, and the page says that the day is UTC. The server's local day would be more familiar, but it would need a second aggregation and would disagree with the repository dashboard around midnight.

The writer copies the entry of the current day from its existing daily aggregates into a `today` object with its date. The heartbeat selects the entry again, so an idle factory moves to the new day. The hub uses the object only when its date is the current UTC day. For a stopped or active factory with an older date the day has no runs. After a crash on an earlier day the values are unknown.

The cost total names how many repositories measured their cost. A repository without steps today counts neither as measured nor as unmeasured, so an idle fleet shows no data instead of full coverage.

### Repository dashboards through one address

`/r/<owner>/<repo>/` serves a repository:

- For an active factory with a dashboard address, the hub requests `./` and `api/status` from the factory and answers with them.
- Otherwise the hub serves `dashboard.html`, and `api/status` answers `503`. An open live page then shows its lost connection notice.

The address in `state.json` can be stale and its port taken by another program. The hub therefore dials only a literal IP address of this machine, replaces an unspecified address with loopback, skips link-local IPv6 addresses because their zone is ambiguous across platforms, and checks that both the status and the page name the expected repository. `<owner>` and `<repo>` only select an entry of the current snapshot and never form a file path.

The hub sends its own plain `GET` and answers with its own headers, so no cookie, credential, header, query or other method crosses it in either direction. It reads the whole answer before it responds. `httputil.ReverseProxy` would forward headers and interim responses before the check and could not fall back to the saved report after a broken body.

The dashboard header has a link to the overview. The page shows it only when its own address ends with `/r/<owner>/<repo>/`, so a page that comes straight from a factory or from a file has no dead link. The hub does not change the page. The browser's Back was not enough: it needs one step per opened section and leads nowhere when the dashboard was opened from a bookmark.

Factories can then listen on `127.0.0.1:0`, and only the hub port is exposed, for example to a private network.

### Assets

The overview reuses the Factory Panel tokens, theme script, provider limit rows and Content Security Policy. A package can embed only its own files, so these parts move from `internal/dashboard` to `internal/panel`. The overview's own template, styles and scripts live in `internal/hub`.

## Risks / Trade-offs

- The hub shows every repository to anyone who can reach its port → there is no default address, and the operations guide recommends loopback or a private network.
- The UTC day changes at a different hour than the operator's day → the page labels the day as UTC.
- A factory with disabled telemetry or another state directory is invisible → the operations guide says so.
- Repositories that use different accounts of one provider share one limits entry → the overview shows the newest reading, and each repository dashboard shows its own.
- A factory of an older version writes no folder or day summary → the row shows them as unknown.
- Repositories that are no longer used stay in the list as stopped → they sort last, and removing their state directory removes the row.

## Migration Plan

Merge after `dashboard-sections`. The new `state.json` fields are optional and old readers ignore them. A rollback needs no cleanup.
