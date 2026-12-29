# Spec Delta

## Purpose

Defines a sample capability used to exercise the delta parser.

## ADDED Requirements

### Requirement: Added requirement
The system SHALL keep fenced headings as data.

```markdown
## REMOVED Requirements
### Requirement: Hidden in an addition
#### Scenario: Hidden scenario
```

#### Scenario: Added scenario
- **WHEN** a fence contains headings
- **THEN** the parser ignores them


### Requirement:   Second addition
The system SHALL trim requirement names.

#### Scenario:Compact scenario
- **WHEN** the scenario prefix has no space
- **THEN** the name is still recognized

## MODIFIED Requirements

### Requirement: Modified requirement
The system SHALL replace the whole block.

~~~
## RENAMED Requirements
- FROM: `### Requirement: Hidden`
- TO: `### Requirement: Still hidden`
~~~

#### Scenario: Replacement scenario
- **WHEN** a block is modified
- **THEN** its scenarios come with it

## REMOVED Requirements

### Requirement: Removed requirement
**Reason**: The behavior is obsolete.

#### Migration
Nothing to migrate.

### Requirement: Removed without reason

## RENAMED Requirements

- FROM: `### Requirement: Old name`
- TO: `### Requirement: New name`

- FROM: `### Requirement:  Spaced old `
- TO: `### Requirement: Spaced new`
