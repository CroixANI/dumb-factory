## ADDED Requirements

### Requirement: Resume work delivered during shutdown
The host SHALL save the review state of a Draft that a shutdown leaves without a finished review. Explicit resume SHALL continue from that state under the existing checks. A restart SHALL NOT continue it automatically.

#### Scenario: Draft without a started review
- **WHEN** a shutdown published an implementation or a repaired head as a Draft and no review of that head started
- **THEN** explicit resume starts the pending review round on that head

#### Scenario: Review or fix delivered before exit
- **WHEN** a shutdown stopped after a review comment or a pushed fix
- **THEN** explicit resume continues with the fix, the promotion or the next review without repeating the comment, fix or push

#### Scenario: State cannot be saved
- **WHEN** the review state of a published Draft cannot be saved
- **THEN** the factory logs that this pull request needs manual handling, and the open pull request keeps its issue claimed

#### Scenario: Interrupted foreground resume
- **WHEN** the first signal arrives during a foreground resume before verified Ready
- **THEN** the current turn finishes and its result is delivered, the command reports that it was stopped by a shutdown and exits with code 1
