# Design

## Context

Each factory writes `<state>/dumb-factory/<owner>/<repo>/state.json` atomically on every transition and every 10 seconds. The file holds the slots, waiting PRs, provider availability, process status, heartbeat and the bound dashboard address. `dashboard.html` next to it is a complete offline report. The live dashboard requests only the relative addresses `api/status` and `./`.

The visual reference is the artboard "Cloud home — all repositories" of the [design canvas](https://claude.ai/artifact/AiNtnaTwCKrDt6puYzMJic). The decisions here take precedence over it.

## Goals / Non-Goals

**Goals:** keep one factory per repository with isolated data. Show stopped and crashed factories too. Leave factories unaffected by the hub. Keep the model of the fleet independent of any output, so that a second output can be added.

**Non-Goals:** starting, stopping or configuring factories. Factories of other OS users, containers or machines. Authentication. Provider limit percentages in the overview. The factory collects them in `limits.json`, and the repository dashboard shows them. A link from a repository dashboard back to the overview: the browser's Back is enough.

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

The root starts the reader and passes each new snapshot to every configured output through one small interface. An output owns its own format and never imports another output. The change `cloud-publishing` adds the second output. The local JSON is private to the embedded page and may change in any release, while a remote contract needs versions. Sharing one structure would tie them together.

### Polling

The reader checks the state directory every 2 seconds and decodes only files whose size or modification time changed. The standard library has no portable file notification. The page polls every 5 seconds like the repository dashboard.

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

A repository needs attention when it has no signal, a waiting slot, a waiting PR or a paused provider.

### Today is the current UTC day

The overview uses the UTC day, like the stored daily aggregates and the Today block of the repository dashboard. Both pages then show the same numbers, and the page says that the day is UTC. The server's local day would be more familiar, but it would need a second aggregation and would disagree with the repository dashboard around midnight.

The writer copies the entry of the current day from its existing daily aggregates into a `today` object with its date. The heartbeat selects the entry again, so an idle factory moves to the new day. The hub uses the object only when its date is the current UTC day. For a stopped factory with an older date the day has no runs.

### Repository dashboards through one address

`/r/<owner>/<repo>/` serves a repository:

- For an active factory with a dashboard address, the hub proxies `./` and `api/status` with `httputil.ReverseProxy`.
- Otherwise the hub serves `dashboard.html`, and `api/status` answers `503`. An open live page then shows its lost connection notice.

The address in `state.json` can be stale and its port taken by another program. The hub therefore dials only a literal IP address, replaces an unspecified address with loopback and checks that the answering status names the expected repository. It never forwards cookies, credentials or other methods. `<owner>` and `<repo>` only select an entry of the current snapshot and never form a file path.

Factories can then listen on `127.0.0.1:0`, and only the hub port is exposed, for example to a private network.

### Assets

The overview reuses the Factory Panel tokens, theme script and Content Security Policy. Its template, styles and scripts live in `internal/hub`.

## Risks / Trade-offs

- The hub shows every repository to anyone who can reach its port → there is no default address, and the operations guide recommends loopback or a private network.
- The UTC day changes at a different hour than the operator's day → the page labels the day as UTC.
- A factory with disabled telemetry or another state directory is invisible → the operations guide says so.
- A factory of an older version writes no folder or day summary → the row shows them as unknown.
- Repositories that are no longer used stay in the list as stopped → they sort last, and removing their state directory removes the row.

## Migration Plan

Merge after `dashboard-sections`. The new `state.json` fields are optional and old readers ignore them. A rollback needs no cleanup.
