## ADDED Requirements

### Requirement: Representable poll interval
Startup and resume SHALL accept positive whole seconds through 9,223,372,036 and reject larger values before acquiring the repository lock. Setup SHALL enforce the same range for explicit input before saving.

#### Scenario: Oversized configuration
- **WHEN** startup or resume reads `poll_interval` of 9223372037
- **THEN** it reports the invalid field and exits with a failure

#### Scenario: Oversized setup input
- **WHEN** the operator enters 9223372037 seconds during setup
- **THEN** setup fails without writing the configuration

#### Scenario: Existing defaults
- **WHEN** setup input is blank or the configuration omits `poll_interval` or specifies a nonpositive value
- **THEN** the effective interval is 30 seconds
