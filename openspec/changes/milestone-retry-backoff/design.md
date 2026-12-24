# Design

## Context

`failMilestone` sets every cooldown to the current time plus `poll_interval`. All milestone completion failures pass through it.

## Goals / Non-Goals

Reduce repeated work for a persistent failure. Retry limits, persistence, new settings and a manual reset command stay outside this change.

## Decisions

- Keep a consecutive failure count per milestone in memory beside the cooldown. The delay is `poll_interval` doubled for each earlier consecutive failure, capped at one hour. A `poll_interval` above one hour is used unchanged.
- Apply the same rule to every failure that already sets a cooldown, so there is one policy.
- Clear the count when the milestone is closed or its archive PR merges and verification succeeds. Cancellation, quota pauses and ineligible milestones neither count nor clear.
- Log the count with the next attempt time.

## Risks / Trade-offs

A fixed external cause may wait up to one hour. Restarting the factory retries immediately.
