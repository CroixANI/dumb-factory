# Spec Delta

## ADDED Requirements

### Requirement: Validated review decisions
The host SHALL reject error envelopes, incomplete or malformed verdicts and approvals with blocker findings across all supported output formats.

#### Scenario: Contradictory approval
- **WHEN** an approval lacks summary or comments, includes a blocker, or appears in an error envelope
- **THEN** the Draft stays unpromoted and the host escalates using a fixed public message while retaining diagnostics locally

### Requirement: Commit-specific review
The host SHALL bind each round to the clean worktree HEAD matching the verified open Draft and identify the reviewed SHA in the round comment.

#### Scenario: Change during review
- **WHEN** the worktree becomes dirty, the local branch or HEAD changes, or the remote head differs or cannot be verified immediately before Ready
- **THEN** the host withholds promotion and escalates for manual inspection on the verified PR

#### Scenario: Fresh review after a fix
- **WHEN** the host pushes a correction
- **THEN** the next round requires the new published SHA to match local HEAD and only approval for that SHA permits promotion
