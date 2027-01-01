# Spec Delta

## ADDED Requirements

### Requirement: Effective agent settings
The existing Coder and Reviewer row and the status data SHALL show the effective settings of each role and refresh after a switch, reset or reload. The settings of a role SHALL end with `(temporary)` only while they differ from the accepted file settings. The dashboard SHALL add no second panel. History SHALL keep the settings of each attempt.

#### Scenario: One temporary role
- **WHEN** only the reviewer differs from the accepted file settings
- **THEN** the reviewer settings end with `(temporary)` and the coder settings have no suffix

#### Scenario: Suffix removed
- **WHEN** the role is reset or switched back to the file values, a reload succeeds or the factory restarts
- **THEN** the suffix of that role disappears

#### Scenario: Failed reload
- **WHEN** a reload fails while a role is temporary
- **THEN** the row keeps its settings and suffix

#### Scenario: Attempt completed after a switch
- **WHEN** an attempt that started before a switch ends after it
- **THEN** history shows the settings it started with, while the row shows the current ones
