# Proposal

## Why

GitHub review and escalation comments are assembled across the publisher, review loop and conflict handler. Editing their Markdown risks changing the exact text used to recognize earlier reviews during recovery.

## What Changes

- Embed four Markdown templates for review results and review, conflict and CI stops.
- Preserve the visible bytes of every comment and cover them with exact tests.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

None. The published format and recovery behavior stay unchanged.

## Impact

Only delivery comment formatting and tests change. No runtime files, external dependencies or version bump.
