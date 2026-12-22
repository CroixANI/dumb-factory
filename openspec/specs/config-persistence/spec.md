# config-persistence Specification

## Purpose

Protect local configuration from incomplete writes and competing first-run sessions.

## Requirements

### Requirement: Private atomic saves
The factory SHALL publish complete JSON configuration files atomically, set mode `0600` on Unix and preserve any previous file if saving fails.

#### Scenario: Replace an existing configuration
- **WHEN** a user saves over a Unix configuration with mode `0644`
- **THEN** readers see the complete old or new configuration and the new file has mode `0600`

#### Scenario: Publication fails
- **WHEN** the factory cannot publish the new configuration
- **THEN** it reports the error and the previous configuration remains unchanged

### Requirement: Exclusive first-run setup
First-run setup SHALL create the configuration only if the destination is still absent at publication.

#### Scenario: Two setups select the same path
- **WHEN** two sessions finish setup for the same missing configuration
- **THEN** only one succeeds and the other reports that the file exists without changing the winner's configuration
