## Context

The release reconciler retries incomplete lookups after a quota pause. A confirmed conflict ends that attempt and puts the milestone on cooldown.

## Goals / Non-Goals

Keep path validation consistent with other GitHub reads. Leave local naming limits, URL checks and release retry policy unchanged.

## Decisions

Decode each repository object and validate its original `full_name` with `repoid.ParsePath`. This avoids a second pattern that can drift from GitHub path rules. Local name validation would reject `.github`. Compare valid names with `strings.EqualFold` without rewriting the response.

Keep the explicit null head check before decoding because GitHub uses it to signal deletion. Only a valid foreign head can be ignored as a fork. Keep the base validity flag in the existing decision order so an independent conflict, such as a wrong milestone, still takes precedence over incomplete base data.

## Risks / Trade-offs

A persistent malformed response can prolong recovery. Test the transition from incomplete data to a confirmed conflict through the release reconciler.
