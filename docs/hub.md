# Overview of all factories

`dumb-factory hub --ui <host:port>` serves one page with every factory of the current user on this machine, for example `dumb-factory hub --ui 127.0.0.1:8090`. It is a separate process that you start and stop on its own. It works from any folder and needs no repository, configuration file, `git` or `gh`. It only reads the state directory. It takes no repository lock, writes no file and has no control that affects a factory. A hub that stops or crashes does not affect them.

- **Repositories.** The hub checks the state directory every 2 seconds and lists each repository whose `state.json` names it. Repositories appear and disappear on an open page without a restart. A repository that you no longer use stays as `stopped`. Delete its state directory to remove the row. A damaged or newer-version file keeps its row with unknown values. The row shows the folder of the clone. A folder inside your home folder starts with `~`, and the tooltip has the full path. A home folder that is `/` or a drive root such as `C:\` is not shortened.
- **Factory state.** `active`: the last heartbeat is at most 60 seconds old. The line below shows how long the factory process has run, for example `up 6h 12m`. `◐ stopping`: such a factory received its first shutdown signal and drains. It counts as active in the totals and the Active filter. `stopped`: an orderly stop. `no signal`: a factory that did not stop sent no heartbeat for more than 60 seconds, or its heartbeat lies in the future. The slots of such a factory are the last known ones, and the row names the time of the last snapshot.
- **Slots and Today.** Squares show the configured slots as working, waiting or free (up to 16 per row; with more slots, 15 squares and the number of hidden ones), and `+N PR` marks PRs that wait for a merge without a slot. A release archive or a repair of a published PR that runs without a slot is not counted as a slot. The row and the total of active factories name it, for example `+ 1 outside slots: release archive waiting for merge`. The `Slots busy` total counts active factories and splits the busy slots into working and waiting. A row shows the runs of the current UTC day and how many of them succeeded, for example `14 runs · 12 ✓`.
- **Cost.** `Cost today` covers the current UTC day. `Cost all time` covers all recorded runs for that repository, even after a restart or on an idle day. It matches **Usage → Details → All-time totals** on the repository dashboard. The total above the rows covers today only. Both columns show how many steps reported a cost when coverage is partial. A period with no agent steps reads `no data`. A period with steps but no reported cost reads `unknown`. A missing field in [`state.json`](operations.md#state-snapshot) also reads `unknown` until an updated factory writes it.
- **PRs that need you.** A line below the row counts the PRs that a person must continue, for example `! 2 PRs need you`. A labelled PR that still holds a slot is in this number. PRs that only wait for a merge are not. The [dashboard](dashboard.md) of the repository lists them with reasons.
- **Provider warnings.** A line below the row names each paused provider and when it resumes. Another line names each limit window that is used up or will run out before its reset at the current pace, for example `! codex wk at 15% · limit ~07:03 at this pace`. It uses the readings of that active or stopping factory from the last 30 minutes. A paused provider has no limit line. The [dashboard](dashboard.md) of the repository shows all limits.
- **Needs attention.** A repository needs attention when it has no signal, a waiting slot, a PR that needs you, a waiting PR, a paused provider or a limit warning.
- **Phones.** On screens up to 700 CSS pixels wide, rows hide the runs and both cost columns. The `Cost today` total stays. The two pages move to a bar at the bottom.
- **Filters** (All, Active, Needs attention, Stopped) select rows and never change the totals. The address keeps the filter, for example `#filter=attention`.
- **Updates.** The page polls `GET /api/overview` every 5 seconds. That JSON belongs to the page and can change in any release. When the hub is unreachable, the page keeps the last data and shows `Connection lost`.

A factory is not listed when telemetry is disabled, when it runs as another user or in a container, or when it uses another state directory, for example with a different `XDG_STATE_HOME`.

The hub has **no authentication** and shows every repository to anyone who can reach its port. It has no default address. Use a loopback address, or an address that only your private network can reach. A missing or malformed address or an invalid flag value opens no port and exits with code `2`. An address in use exits with code `1`. `SIGINT` and `SIGTERM` stop the hub with code `0`.

## Statistics

Open [Statistics](statistics.md) with the tabs in the header. See [Schedule](statistics.md#schedule) for `--time-zone` and `--quiet-hours`.

## Repository dashboards through the hub

A click anywhere on a repository row opens its dashboard under `/r/<owner>/<repo>/` on the hub's port. While a factory is active or stopping and runs with `--ui`, the hub shows its live dashboard. Otherwise it shows the saved report, `dashboard.html`. A repository without a saved report answers `404`. A live page that is open when its factory stops keeps its last data and shows `Connection lost`. A saved report does not update by itself, so reload it.

Only the hub needs an address that other devices can reach. Let the factories listen on loopback, where port `0` picks a free port for each:

```sh
dumb-factory --ui 127.0.0.1:0              # in the clone of each repository
dumb-factory hub --ui 192.168.1.10:8090   # once, on the private address of this machine
```

The hub takes the address of a live dashboard from `state.json`. It connects only to an IP address of this machine, and to loopback when the factory listens on every interface. It does not use a link-local IPv6 address and shows the saved report instead. An answer counts only when it is a dashboard of the expected repository. When another program has taken the port, or nothing answers within 5 seconds, the hub shows the saved report. The hub passes no cookies, credentials or headers to a factory, serves only listed repositories and answers `404` for any other path.
