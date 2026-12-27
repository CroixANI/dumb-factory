## ADDED Requirements

### Requirement: Identify publication attempts before execution
The release workflow SHALL set run-name before any job starts using the prefix `Release | ` followed by the triggering milestone title or pushed tag name. This marker SHALL preserve existing publication triggers, permissions and verification rules.

#### Scenario: Early milestone failure
- **WHEN** closing milestone `release/0.0.10 Factory Panel` triggers a run that fails during preparation
- **THEN** its display title is `Release | release/0.0.10 Factory Panel` even though no release was published

#### Scenario: Tag retry
- **WHEN** pushing tag `release/0.0.10` triggers publication
- **THEN** the display title is `Release | release/0.0.10`
