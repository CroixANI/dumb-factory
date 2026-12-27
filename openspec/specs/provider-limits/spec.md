# provider-limits Specification

## Purpose

Defines how the factory learns the used share and reset time of provider quota windows, how fresh a reading is and how the operator selects the providers to read.

## Requirements

### Requirement: Limits from factory runs
The factory SHALL record the five-hour and weekly windows that Claude Code reports while a coder or reviewer runs, in continuous mode, with `--once` and during `resume`. It SHALL NOT start an additional call for them.

#### Scenario: Windows reported during a run
- **WHEN** a Claude run reports that 15% of its five-hour window and 7% of its weekly window are used
- **THEN** the Claude row shows both percentages and their reset times before the run ends

#### Scenario: Unknown event format
- **WHEN** a limit event has no windows or an unexpected structure
- **THEN** the run continues, its result and quota detection are unaffected and no value is recorded from the event

### Requirement: Background limit reads
In continuous mode the factory SHALL read the limits of each selected provider that has no reading younger than the configured interval. A read SHALL NOT delay scheduling, rendering or shutdown and SHALL end after at most 30 seconds. With `--once` and `resume` the factory SHALL NOT start background reads.

#### Scenario: Recent reading from a run
- **WHEN** a Claude run reported its windows 3 minutes ago and the interval is 10 minutes
- **THEN** the factory starts no background read for Claude

#### Scenario: Idle factory
- **WHEN** no run reported the limits of a selected provider for 10 minutes
- **THEN** the factory reads them once in the background

#### Scenario: Provider program hangs
- **WHEN** the program does not answer within 30 seconds
- **THEN** the factory stops it with its child processes and work in every slot continues

### Requirement: No model use
A background read SHALL use a provider interface that reports account limits without a model turn. It SHALL NOT read credential files, call undocumented HTTP endpoints or redeem limit resets. A read that reports model turns or cost above zero SHALL record nothing, and the factory SHALL NOT read that provider again before it restarts, instead of extending the interval. The log SHALL report this once with a reason code. Readings from runs and reads of other providers SHALL continue.

#### Scenario: Codex read
- **WHEN** the factory reads Codex limits
- **THEN** it starts no Codex thread or turn

#### Scenario: Read that used the model
- **WHEN** the answer to a Claude read reports one turn
- **THEN** nothing is recorded, the log warns that Claude is not read again before a restart and no further background read of Claude starts

### Requirement: Failed limit reads
A failed or malformed read SHALL keep the last reading with its original observation time and SHALL NOT record a zero. Repeated failures of one provider SHALL extend its interval up to two hours without affecting other providers. The log SHALL report the first failure and the recovery with a reason code and without provider output.

#### Scenario: Signed-out provider
- **WHEN** Codex answers that authentication is required
- **THEN** its row keeps the last reading or `no data yet`, and Claude is still read on time

### Requirement: Measured and unknown windows
The factory SHALL convert every source to a used percentage from 0 to 100. A window that a source does not report SHALL be unknown. The stored reading and the status API leave it out, and the page does not draw it. Windows SHALL be identified by their length, and a window that is neither five hours nor one week long SHALL be ignored. A share slightly above 1 in a Claude run SHALL be shown as 100%. An event with a share above 2 SHALL be ignored.

#### Scenario: Remaining share
- **WHEN** Antigravity reports a remaining share of 0.25
- **THEN** the window is 75% used

#### Scenario: Unused window without a reset
- **WHEN** Antigravity reports a remaining share of 1 without a valid reset time
- **THEN** the window is 0% used, its reset is unknown and it has no projection

#### Scenario: Remaining share is missing
- **WHEN** Antigravity reports a window without its remaining share
- **THEN** the used percentage is unknown

#### Scenario: Claude share above 1
- **WHEN** a Claude run reports a used share of 1.01
- **THEN** the window is 100% used

#### Scenario: Claude share in another unit
- **WHEN** a Claude run reports a used share above 2
- **THEN** no value is recorded from the event

#### Scenario: Only a weekly Codex window
- **WHEN** Codex reports a primary window of one week and no secondary window
- **THEN** the five-hour window is unknown and the row shows only the weekly window with its share

#### Scenario: Other window length
- **WHEN** Codex reports a primary window of 15 minutes
- **THEN** it is not shown as the five-hour window

### Requirement: Reported windows on the page
A row with a reading SHALL show only the windows that the reading contains, the five-hour window before the weekly one, and SHALL NOT mention a window that the reading lacks. Its bar SHALL show the five-hour window when the reading contains it and otherwise the weekly window. Stale marks, pace, projections, needs attention and pause facts SHALL apply to a row with one window as to a row with two. The rule changes only the page.

#### Scenario: Weekly-only row
- **WHEN** a reading contains only a weekly window that is 7% used
- **THEN** the row shows `wk 7%`, and its bar shows the weekly window with its elapsed mark and names it in its accessible label

#### Scenario: Stale weekly-only row
- **WHEN** a reading with only a weekly window is 45 minutes old
- **THEN** the row has the stale mark and the bar of the weekly window without an elapsed mark

### Requirement: Unknown windows on the page
A contained window with an unknown used share SHALL stay visible as 0% with `no data yet`. A row without a reading, or with a reading without a known window, SHALL show both windows as 0% with one `no data yet` and an empty five-hour bar.

#### Scenario: Reported window with an unknown share
- **WHEN** a reading contains a five-hour window with a reset time and no used share, and a measured weekly window
- **THEN** the row shows the five-hour window as 0% with `no data yet` beside the weekly share, and the bar stays on the five-hour window with `no data yet`

#### Scenario: Provider without a reading
- **WHEN** a configured provider was never read
- **THEN** its row shows both windows as 0% with `no data yet` and an empty five-hour bar

### Requirement: Separate quotas of one provider
The factory SHALL keep one entry for each model group with its own quota and one entry for a shared quota. A newer reading of a provider SHALL replace all of its entries. A reading older than the stored one SHALL be ignored, unless the stored time lies in the future. Then the older reading SHALL replace it.

#### Scenario: Antigravity groups
- **WHEN** Antigravity reports Gemini and Claude/GPT quotas
- **THEN** each group has its own row

#### Scenario: Readings arrive out of order
- **WHEN** two parallel runs report limits and the older reading arrives last
- **THEN** the newer reading stays

#### Scenario: Stored time in the future
- **WHEN** the clock was corrected backwards and the stored reading has a later time than the current one
- **THEN** a new reading replaces it

### Requirement: Stale limit readings
The page SHALL mark a reading that is more than 30 minutes old at snapshot time as stale and keep its value and observation time visible. A stale reading SHALL NOT count as ahead of pace, show a projected limit time or cause a needs-attention entry.

#### Scenario: Reads keep failing
- **WHEN** the last reading of a provider was 45 minutes ago and showed 72% used after 41% of the window
- **THEN** the row shows 72% with its observation time and a stale mark, and needs attention does not name it

### Requirement: Stored limit readings
The last reading of each provider SHALL survive a restart with its observation time. A missing, damaged or newer-versioned file SHALL NOT prevent the factory from starting. A reading that changes no value SHALL NOT move the time of the last data change.

#### Scenario: Restart
- **WHEN** the factory restarts 5 minutes after a reading
- **THEN** the page shows the reading with its original observation time

#### Scenario: Damaged file
- **WHEN** the stored readings cannot be decoded
- **THEN** the factory logs a warning and starts without readings

### Requirement: Limit configuration
The optional `provider_limits` object SHALL accept `providers`, the providers to read in the background, and `poll_minutes`, from 5 to 15 with a default of 10. Without `providers` the factory SHALL read the configured coder and reviewer providers except Antigravity. An empty list SHALL turn background reads off. An unknown provider or an interval out of range SHALL stop startup with an error.

#### Scenario: Antigravity is not listed
- **WHEN** Antigravity is the reviewer and `providers` is absent
- **THEN** the factory never runs the Antigravity usage command

#### Scenario: Provider outside the workflow
- **WHEN** `providers` lists Codex and neither role uses it
- **THEN** the page gains a Codex row after the first successful read

#### Scenario: Background reads turned off
- **WHEN** `providers` is an empty list
- **THEN** the factory still records the limits that Claude runs report

### Requirement: Limits never control work
Limit readings SHALL NOT pause, resume, delay or reorder work. Only a verified quota failure SHALL pause a provider.

#### Scenario: Fully used window
- **WHEN** a reading shows 100% used and no call was rejected
- **THEN** the provider status stays unchanged and the next task starts as usual

### Requirement: Private limit data
The snapshot, the status API, stored files and logs SHALL contain only the provider, model group, windows, source and observation time of a reading. They SHALL NOT contain account identifiers, plan details, credit balances or raw provider output.

#### Scenario: Codex account identifier
- **WHEN** the Codex answer contains an account identifier and credits
- **THEN** neither appears in `limits.json`, `/api/status` or the log
