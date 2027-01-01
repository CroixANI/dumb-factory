# Spec Delta

## ADDED Requirements

### Requirement: Factory merge wait on the page
The page SHALL show the factory merge wait of a task apart from its human wait. Factory merge wait SHALL stay in the elapsed and the adjusted delivery time and in the time after Ready, SHALL NOT be reduced by quiet hours and SHALL NOT count as human wait. Slot time that waits for a merge SHALL keep including it.

#### Scenario: Factory merge during quiet hours
- **WHEN** quiet hours are `00:00-10:00` UTC and the factory merges a pull request at 03:00 UTC after two minutes of factory merge wait and no human wait
- **THEN** the task shows two minutes of factory merge wait, no human wait, and equal elapsed and adjusted delivery times

#### Scenario: Mixed wait
- **WHEN** a final merge wait holds five minutes of factory merge wait and three hours of human wait, two of them in quiet hours
- **THEN** the task shows five minutes of factory merge wait and three hours of human wait, and the adjusted delivery time is two hours shorter than the elapsed time

## MODIFIED Requirements

### Requirement: Quiet hours in merge and After Ready signals
With a range set, the merge and After Ready signals SHALL compare adjusted times under the current schedule. Each sample SHALL use delivered tasks with positive known elapsed time and known adjusted time, including adjusted zero. Merge SHALL count only the human part of the final merge wait outside quiet hours, with or without a range, and its sample SHALL use only tasks whose final merge wait holds human wait. After Ready SHALL subtract human wait during quiet hours across all confirmed waits.

#### Scenario: Merge signal with a measured zero
- **WHEN** ten human merge waits in each period have positive elapsed times, the earlier waits all fall within quiet hours, and the current waits each have ten minutes outside quiet hours
- **THEN** the merge signal compares a known median of zero with ten minutes and counts ten tasks in each sample

#### Scenario: CI stays in After Ready
- **WHEN** a known After Ready wait has 20 minutes of CI and 60 minutes of human merge wait, all in quiet hours
- **THEN** the After Ready signal sample uses 20 minutes, and the merge signal sample uses zero

#### Scenario: Two waits across a repair
- **WHEN** quiet hours are `00:00-10:00` UTC, waits run from 20:00 to 08:00 and 08:40 to 09:00 UTC, and each head passes CI five minutes into its wait
- **THEN** After Ready falls from 12 hours 20 minutes to 4 hours 5 minutes and the final merge wait falls from 15 minutes to zero

#### Scenario: Tasks merged by the factory
- **WHEN** a period has ten tasks merged by a person and ten merged by the factory with no human wait
- **THEN** the merge signal counts ten tasks in its sample

#### Scenario: Mixed final wait
- **WHEN** a final merge wait holds five minutes of factory merge wait and 30 minutes of human wait outside quiet hours
- **THEN** the merge signal sample uses 30 minutes for that task
