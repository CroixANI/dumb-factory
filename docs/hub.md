# Overview of all factories

`dumb-factory hub --ui <host:port>` serves one page with every factory of the current user on this machine, for example `dumb-factory hub --ui 127.0.0.1:8090`. It is a separate process that you start and stop on its own. It works from any folder and needs no repository, configuration file, `git` or `gh`. It only reads the state directory. It takes no repository lock, writes no file and has no control that affects a factory. A hub that stops or crashes does not affect them.

- **Repositories.** The hub checks the state directory every 2 seconds and lists each repository whose `state.json` names it. Repositories appear and disappear on an open page without a restart. A repository that you no longer use stays as `stopped`. Delete its state directory to remove the row. A damaged or newer-version file keeps its row with unknown values. The row shows the folder of the clone. A folder inside your home folder starts with `~`, and the tooltip has the full path. A home folder that is `/` or a drive root such as `C:\` is not shortened.
- **Factory state.** `active`: the last heartbeat is at most 60 seconds old. The line below shows how long the factory process has run, for example `up 6h 12m`. `◐ stopping`: such a factory received its first shutdown signal and drains. It counts as active in the totals and the Active filter. `stopped`: an orderly stop. `no signal`: a factory that did not stop sent no heartbeat for more than 60 seconds, or its heartbeat lies in the future. The slots of such a factory are the last known ones.
- **Slots and Today.** Squares show the configured slots as working, waiting or free (at most 16 per row, with the number of hidden ones), and `+N PR` marks PRs that wait for a merge without a slot. A release archive or a repair of a published PR that runs without a slot is not counted as a slot. The row and the total of active factories name it, for example `+ 1 outside slots: release archive waiting for merge`. The `Slots busy` total counts active factories and splits the busy slots into working and waiting. A row shows the runs of the current UTC day and how many of them succeeded, for example `14 runs · 12 ✓`. Runs and cost come from `today` in [`state.json`](operations.md#state-snapshot) and match the repository dashboard. Cost reads `unknown` when no step reported it and `no data` when no step ran. A factory of an older version writes no summary, so its values are unknown.
- **Provider limits.** One block at the top shows each provider once, with the newest reading of all repositories (including stopped ones) and its time. Phones show one short line per row, as in the [dashboard](dashboard.md), without the time of the reading. A reading older than 30 minutes is `stale`. If repositories use different accounts of one provider, only the newest reading shows.
- **Needs attention.** A repository needs attention when it has no signal, a waiting slot, a waiting PR or a paused provider.
- **Phones.** On screens up to 700 CSS pixels wide, rows leave out the runs and the cost. The `Cost today (UTC)` total stays.
- **Filters** (All, Active, Needs attention, Stopped) select rows and never change the totals. The address keeps the filter, for example `#filter=attention`.
- **Statistics.** The [Statistics link](#statistics) below the totals shows the number of signals for 7 days across all repositories once enough data is available.
- **Updates.** The page polls `GET /api/overview` every 5 seconds. That JSON belongs to the page and can change in any release. When the hub is unreachable, the page keeps the last data and shows `Connection lost`.

A factory is not listed when telemetry is disabled, when it runs as another user or in a container, or when it uses another state directory, for example with a different `XDG_STATE_HOME`.

The hub has **no authentication** and shows every repository to anyone who can reach its port. It has no default address. Use a loopback address, or an address that only your private network can reach. A missing or malformed address or an invalid flag value opens no port and exits with code `2`. An address in use exits with code `1`. `SIGINT` and `SIGTERM` stop the hub with code `0`.

## Statistics

`/statistics` shows cost, time, slot use, agent work and the most expensive and slowest tasks for the last 7 or 30 UTC days, next to the period before. The address keeps the selection, for example `/statistics?days=30&repository=owner/repo`. An unknown period shows 7 days. An unknown repository or a malformed address shows no figures. Each case shows a notice. The page is read-only and updates like the overview. On screens up to 700 pixels wide, the sections after the repositories start collapsed. The hub reads its data separately, so the overview does not wait for it. A repository whose data is missing, outdated or not readable counts in no figure, and its row gives the reason.

**Signals** below the five main figures show which values reached a threshold for the selected period and repositories. Each signal shows the numbers behind it. Slot signals name the repository. Weekly limits use the latest reading for each provider group. Signals do not affect **Needs attention**.

Two flags after `hub` set the schedule of this page. They change no factory and apply to all recorded data.

| Flag | Default | Value |
|---|---|---|
| `--time-zone <IANA name>` | The time zone of the server | For example `Europe/Warsaw`. The binary contains the time zone database. An empty value and `Local` are invalid. |
| `--quiet-hours <HH:MM-HH:MM>` | Off | Two different 24-hour clock times. The range repeats daily, includes its start and excludes its end. An end before the start is on the next day. |

With quiet hours, the page also shows adjusted times for delivery, After Ready, merge and human wait. Adjusted time is elapsed time without human wait during quiet hours. CI and agent work during quiet hours still count. The delivery time figure at the top and each repository row show it only if it is known for at least half of their tasks. The phase table always shows it with its coverage. For slot time that waits for merges, the page also shows the part outside quiet hours. An invalid value exits with code `2` and names the flag and the value. For example, on a mini PC whose owner sleeps at night:

```sh
dumb-factory hub --ui 192.168.1.10:8090 --time-zone Europe/Warsaw --quiet-hours 00:00-10:00
```

## Repository dashboards through the hub

A click anywhere on a repository row opens its dashboard under `/r/<owner>/<repo>/` on the hub's port. While a factory is active or stopping and runs with `--ui`, the hub shows its live dashboard. Otherwise it shows the saved report, `dashboard.html`. A repository without a saved report answers `404`. A live page that is open when its factory stops keeps its last data and shows `Connection lost`. A saved report does not update by itself, so reload it.

Only the hub needs an address that other devices can reach. Let the factories listen on loopback, where port `0` picks a free port for each:

```sh
dumb-factory --ui 127.0.0.1:0              # in the clone of each repository
dumb-factory hub --ui 192.168.1.10:8090   # once, on the private address of this machine
```

The hub takes the address of a live dashboard from `state.json`. It connects only to an IP address of this machine, and to loopback when the factory listens on every interface. It does not use a link-local IPv6 address and shows the saved report instead. An answer counts only when it is a dashboard of the expected repository. When another program has taken the port, or nothing answers within 5 seconds, the hub shows the saved report. The hub passes no cookies, credentials or headers to a factory, serves only listed repositories and answers `404` for any other path.
