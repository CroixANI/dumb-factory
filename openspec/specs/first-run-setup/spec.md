# first-run-setup Specification

## Purpose

Collect a usable configuration on first launch and allow a fresh attempt after interrupted input.

## Requirements

### Requirement: Complete interactive input before saving

Setup SHALL require a newline for each of the six prompts, trim answers and validate required fields before writing configuration.

#### Scenario: Interrupted input
- **WHEN** EOF or a read error interrupts any answer, including a partial final line
- **THEN** setup returns the input error and leaves the configuration path untouched

#### Scenario: Invalid required answer
- **WHEN** the repository is missing or malformed, or the coder binary or workflow skill path is blank
- **THEN** setup reports the invalid field and leaves the configuration path untouched

#### Scenario: Optional answers
- **WHEN** the user submits a valid repository, coder and skill followed by three blank lines
- **THEN** setup saves an empty label filter, a 30-second poll interval and one slot
