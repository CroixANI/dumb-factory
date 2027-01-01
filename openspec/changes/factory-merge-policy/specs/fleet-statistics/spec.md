# Spec Delta

## ADDED Requirements

### Requirement: Factory merge wait on the page
The page SHALL show factory merge wait separately from human wait, in task times and in slot time. Factory merge wait SHALL NOT be reduced by quiet hours and SHALL NOT enter the human wait figures, the adjusted delivery time or the merge signal. The merge signal SHALL use only tasks whose final merge wait holds human wait.

#### Scenario: Factory merge during quiet hours
- **WHEN** quiet hours are `00:00-10:00` UTC and the factory merges a pull request at 03:00 UTC after two minutes of factory merge wait
- **THEN** the task shows two minutes of factory merge wait, no human wait, and equal elapsed and adjusted delivery times

#### Scenario: Merge signal
- **WHEN** a period has ten tasks merged by a person and ten merged by the factory with no human wait
- **THEN** the merge signal counts ten tasks in its sample
