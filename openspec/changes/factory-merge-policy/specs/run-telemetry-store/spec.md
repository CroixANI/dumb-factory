# Spec Delta

## ADDED Requirements

### Requirement: Factory merge wait
The store SHALL record, within each merge wait after Ready, the intervals in which the factory was the party to merge. The factory SHALL be that party while the mode is `merge`, the repository is ready, the current head has a `low` assessment, a worker holds a slot for the pull request and the attempt limit for the head is not reached. These intervals SHALL NOT count as human wait. Every other part of the merge wait SHALL count as before.

#### Scenario: Low tier merged by the factory
- **WHEN** a `low` pull request becomes Ready at 12:00, CI passes at 12:05 and the factory merges at 12:06 in `merge` mode with a ready repository
- **THEN** the record holds one minute of factory merge wait and no human wait

#### Scenario: Attempt limit reached during the wait
- **WHEN** CI passes at 12:05, the factory is the party to merge until three rejections at 12:10, and a person merges at 15:10
- **THEN** the record holds five minutes of factory merge wait and three hours of human wait

#### Scenario: Report mode
- **WHEN** a `low` pull request waits in `report` mode
- **THEN** the whole merge wait counts as before and the record holds no factory merge wait
