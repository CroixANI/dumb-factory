# feature-auto-close Specification

## Purpose

Defines opt-in automatic closure of parent `type:feature` issues once all of their linked child tasks have been completed and closed, while protecting draft or empty features from premature closure.

## Requirements

### Requirement: Opt-in automatic feature closure
The system SHALL provide an `auto_close_features` boolean setting in `config.json` (defaulting to `false`) that, when enabled, automatically closes open `type:feature` issues whose child tasks are all closed.

#### Scenario: Disabled by default
- **WHEN** `config.json` omits `auto_close_features` or sets it to `false`
- **THEN** `dumb-factory` leaves open `type:feature` issues open even when all of their child tasks are closed

#### Scenario: Idle-only evaluation
- **WHEN** `auto_close_features` is `true` and one or more worker slots are currently active
- **THEN** `dumb-factory` defers feature closure checks until all active worker slots become idle

### Requirement: Multi-source child task discovery with empty-feature guard
The system SHALL discover child tasks for a `type:feature` issue from its body checklist, `Part of #<F>` references in repository issues, and native GitHub sub-issues when available, and SHALL close the feature only when at least one child task is discovered and every discovered child task is closed.

#### Scenario: Feature closes when all linked child tasks are closed
- **WHEN** `auto_close_features` is `true`, open `type:feature` issue `#9` references child tasks `#10` and `#11` (via checklist `- [ ] #10` / `- [x] #10`, `Part of #9`, or native `subIssues`), and both `#10` and `#11` are `CLOSED`
- **THEN** `dumb-factory` posts a concise summary comment listing the completed child tasks and closes `#9`

#### Scenario: Feature stays open while any child task remains open
- **WHEN** `type:feature` issue `#9` has child tasks `#10` (`CLOSED`) and `#11` (`OPEN`)
- **THEN** `dumb-factory` leaves `#9` open and logs the remaining open child issue numbers

#### Scenario: Feature closes with only closed native sub-issues in other repositories
- **WHEN** an open `type:feature` issue has no local child tasks and its native sub-issues `owner/repo-a#10` and `owner/repo-b#10` are both confirmed `CLOSED`
- **THEN** `dumb-factory` lists both repository-qualified references in the closure comment and closes the Feature

#### Scenario: Empty draft feature is never auto-closed
- **WHEN** an open `type:feature` issue has zero linked child tasks
- **THEN** `dumb-factory` skips closing it and logs that no child tasks were found, preventing premature closure of draft features

### Requirement: Complete child discovery before closure
The host SHALL combine checklist references, all pages of repository issues and all supported native sub-issue pages before closing a Feature.

#### Scenario: Incomplete child set
- **WHEN** a later page contains an open child or a supported relationship query fails
- **THEN** the Feature stays open and the host warns on query failure

#### Scenario: Unsupported sub-issues
- **WHEN** native sub-issues are explicitly unsupported
- **THEN** complete textual discovery remains sufficient if at least one child exists and all children are confirmed closed
