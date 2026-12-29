# sample-capability Specification

## Purpose

Defines a sample capability used to exercise the main spec parser.

## Design rationale

The parser keeps this section as raw bytes.

### Background

```markdown
## ADDED Requirements
### Requirement: Hidden in rationale
#### Scenario: Hidden scenario
```

## Requirements

### Requirement: First requirement
The system SHALL keep fenced headings as data.

````text
### Requirement: Hidden in a requirement
```
## Requirements
```
````

~~~
#### Scenario: Hidden tilde scenario
```
~~~

#### Scenario: First scenario
- **WHEN** a fence contains headings
- **THEN** the parser ignores them

##### Scenario: Deep heading is raw

#### Notes
This heading is raw text.

#### Scenario: Second scenario
- **WHEN** a requirement has two scenarios
- **THEN** both are recognized


### Requirement:   Second requirement
The system SHALL trim requirement names.

#### Scenario:Compact scenario
- **WHEN** the scenario prefix has no space
- **THEN** the name is still recognized

## Notes

Unrelated trailing section.
