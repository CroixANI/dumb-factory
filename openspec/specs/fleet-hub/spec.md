# fleet-hub Specification

## Purpose

Defines the read-only hub that shows every factory of one user on one machine on a single page and opens each repository dashboard through one address.

## Requirements

### Requirement: Hub command
`dumb-factory hub --ui <host:port>` SHALL serve the overview until it receives `SIGINT` or `SIGTERM`. It SHALL work outside a repository and without a configuration file, `git` or `gh`. It SHALL open no port without an explicit address.

#### Scenario: Start without an address
- **WHEN** the operator runs `dumb-factory hub` without `--ui` or with a malformed address
- **THEN** the command opens no port and exits with code `2`

#### Scenario: Address in use
- **WHEN** another process already listens on the address
- **THEN** the command reports the error and exits with code `1`

### Requirement: Hub independence
The hub SHALL only read factory data. It SHALL NOT take a repository lock, change a factory file or offer a control that affects a factory. Factories SHALL behave the same with and without a hub.

#### Scenario: Hub stops
- **WHEN** the hub crashes or stops while factories work
- **THEN** the factories continue without a warning or delay

#### Scenario: Write request
- **WHEN** a client sends a request with a method other than `GET` or `HEAD`
- **THEN** the hub rejects it and forwards nothing to a factory

### Requirement: Repository discovery
The hub SHALL list every repository whose state is stored in the user's state directory, wherever its clone is located, without a list of folders. New and removed repositories SHALL appear without a restart.

#### Scenario: New factory
- **WHEN** a factory starts for a repository that the hub has not seen
- **THEN** the repository appears on an open page within 10 seconds

#### Scenario: Unrelated directories
- **WHEN** the state directory also contains logs, backups or a state file that names another repository
- **THEN** the hub does not list them

#### Scenario: Unreadable state
- **WHEN** a state file is damaged or written by an unsupported newer version
- **THEN** its repository stays listed with unknown values and the other repositories are unaffected

### Requirement: Factory state
The overview SHALL show each factory as `active`, `stopping`, `stopped` or `no signal`, each with a glyph and a word. A factory SHALL count as active only while its last heartbeat is at most 60 seconds old. A stopping factory SHALL count as active in totals and filters. The header of the overview and of the Statistics page SHALL link both pages and mark the open one. An `active` factory SHALL show how long its process has run, with minute precision, and an open page SHALL keep that time current. A missing start time or one in the future SHALL show no such time.

#### Scenario: Uptime
- **WHEN** an active factory started 6 hours and 12 minutes ago
- **THEN** the overview shows `up 6h 12m` below its state

#### Scenario: Orderly stop
- **WHEN** a factory shuts down normally
- **THEN** the overview shows `stopped` and how long ago it stopped, or the date after the first day

#### Scenario: Agents finish before the stop
- **WHEN** a factory received its first shutdown signal and agents are still running
- **THEN** the overview shows `stopping` with the current slots and keeps the link to its live dashboard

#### Scenario: Crash
- **WHEN** a factory is killed and sends no heartbeat for more than 60 seconds
- **THEN** the overview shows `no signal`, the age and the time of the last report and the slots as last known

### Requirement: Slot overview
Each row SHALL show configured slots as `working`, `waiting` or `free` with exact counts in text. A slot SHALL be waiting while its provider is paused or while it waits for a merge. A PR that released its slot SHALL be counted separately from slots. Work without a slot, such as a release archive, SHALL NOT change the slot counts. The row SHALL name it and state when it waits for a merge.

#### Scenario: Released PRs
- **WHEN** a factory with four slots works on three of them and monitors two PRs that released their slots
- **THEN** the row shows three working slots, one free slot and `+2 PR`

#### Scenario: Many slots
- **WHEN** a factory has more slots than fit in the row
- **THEN** the row shows the number of hidden squares and the text still counts every slot

#### Scenario: Release archive
- **WHEN** a factory with two free slots waits for the merge of its release archive
- **THEN** the row and the slot total show no busy slot and name one release archive outside the slots that waits for merge

### Requirement: Day summary
Each row SHALL show the runs started, how many of them succeeded and the cost measured on the current UTC day, and the page SHALL state that the day is UTC. The values SHALL match the Today summary of the repository dashboard for the same data. Cost SHALL show `unknown` when no step reports it and SHALL NOT read as zero. On screens up to 700 CSS pixels wide the rows SHALL leave out runs and cost, and the total cost SHALL stay.

#### Scenario: Runs of the day
- **WHEN** 14 runs started today and 12 of them succeeded
- **THEN** the row shows `14 runs · 12 ✓`, and assistive technology reads the check mark as a word

#### Scenario: Partial total
- **WHEN** one of seven repositories reports no cost for its steps today
- **THEN** its row shows `unknown` and the total states that six of seven repositories are measured

#### Scenario: Factory stopped yesterday
- **WHEN** a stopped factory last reported on an earlier UTC day
- **THEN** its row shows no runs today

#### Scenario: Older factory version
- **WHEN** a state file has no day summary
- **THEN** its row shows today's values as unknown

### Requirement: Fleet summary and filters
The overview SHALL show active and all factories, busy slots and capacity of active factories, split into working and waiting, with their work outside slots, repositories that need attention and today's cost. Filters SHALL offer all, active, needing attention and stopped repositories without changing the totals. A repository needs attention when it has no signal, a waiting slot, a PR that needs the owner, a waiting PR, a paused provider or a limit warning. The last pause of a stopped factory SHALL NOT count.

#### Scenario: Provider pause
- **WHEN** a provider of an active factory is paused
- **THEN** its row names the provider and the next attempt, and the repository counts as needing attention

#### Scenario: Narrow screen
- **WHEN** the overview opens on a screen 360 CSS pixels wide
- **THEN** every row stays readable, its state stands to the right of the name, also beside a long name, and the page does not scroll sideways

### Requirement: PRs that need the owner
The row SHALL state how many PRs of the repository need the owner in a line with the style of the limit warnings. A labelled PR that still occupies a slot SHALL be in this number. PRs that only wait for a merge SHALL NOT be in it, and a PR in this number SHALL NOT be counted as a waiting PR.

#### Scenario: Two stopped PRs
- **WHEN** automation stopped on two open PRs of a factory and a third PR waits for its merge
- **THEN** the row shows `! 2 PRs need you` and `+1 PR`, and the repository counts as needing attention

### Requirement: Provider limit warnings
The overview SHALL NOT show the usage of every provider. The row of an active or stopping factory SHALL name each limit window that is used up or that runs out before its reset at the current pace, with the used share and the projected time. It SHALL use only readings of that factory that are at most 30 minutes old and SHALL leave out paused providers and windows that ended.

#### Scenario: Limit ahead of pace
- **WHEN** an active factory read 80% of a 5-hour limit halfway through its window
- **THEN** its row names the provider, `5h`, 80% and the projected time, and the repository counts as needing attention

#### Scenario: Old reading
- **WHEN** the newest reading of a factory is older than 30 minutes
- **THEN** its row shows no limit warning

### Requirement: Live overview
An open overview SHALL update itself and keep the filter, focus and scroll position. When the hub is unreachable, it SHALL keep the last data, say that the connection is lost and show the last successful check. The overview SHALL carry a fingerprint of its embedded styles, scripts and templates. When a refreshed page carries another fingerprint, the tab SHALL reload as a whole instead of replacing the content.

#### Scenario: Hub restart
- **WHEN** the hub restarts while a page is open
- **THEN** the page reports the lost connection and, with unchanged styles, scripts and templates, recovers without a reload

#### Scenario: Hub update
- **WHEN** a hub with other embedded styles, scripts or templates replaces the one an open page was loaded from
- **THEN** the page reloads as a whole and keeps the filter in its address and the chosen theme

### Requirement: Repository dashboard through the hub
The hub SHALL open the dashboard of a listed repository under its own address: the live dashboard while an active factory serves one, otherwise the saved report. Both SHALL link back to the overview. A dashboard that is opened without the hub SHALL NOT show that link. The whole repository row SHALL open the dashboard and SHALL contain exactly one link, whose name starts with the repository name, with a visible focus. The row SHALL show the folder of the clone with `~` for the user's home folder and the full path in a tooltip. A home folder that is a filesystem root, `/` or a drive root, SHALL NOT be shortened.

#### Scenario: Folder beside the home folder
- **WHEN** the home folder is `/home/user` and a clone is in `/home/user2/app`
- **THEN** the row shows `/home/user2/app`

#### Scenario: Live dashboard on loopback
- **WHEN** an active factory listens on loopback and the hub is opened from another device
- **THEN** the live dashboard opens through the hub and keeps updating

#### Scenario: Stopped factory
- **WHEN** the operator opens a repository whose factory is stopped or serves no live dashboard
- **THEN** the hub shows the saved report

#### Scenario: Return to the overview
- **WHEN** the operator opens a repository dashboard through the hub from a bookmark
- **THEN** the header links to the overview, also on a screen 360 CSS pixels wide

#### Scenario: Port taken by another program
- **WHEN** the recorded dashboard address answers for another repository or program
- **THEN** the hub discards that answer and shows the saved report

#### Scenario: Unknown repository
- **WHEN** a request names a repository that is not listed or contains path traversal
- **THEN** the hub answers `404` and reads no file for it
