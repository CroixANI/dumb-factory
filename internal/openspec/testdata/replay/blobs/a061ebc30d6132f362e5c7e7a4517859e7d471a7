# Design

## Context

`failMilestone` sets every cooldown to the current time plus `poll_interval`. Failures that set a milestone cooldown pass through it.

## Goals / Non-Goals

Reduce repeated work for a persistent failure. Retry limits, persistence, new settings and a manual reset command stay outside this change. So do failures to list milestones and the recheck loop in `archiveResume` after a quota pause, which retries a read every `poll_interval` without starting an agent.

## Decisions

- Keep a consecutive failure count per milestone in memory beside the cooldown. The delay is `poll_interval` doubled for each earlier consecutive failure, capped at one hour. A `poll_interval` above one hour is used unchanged.
- Apply the same rule to every failure that already sets a cooldown, so there is one policy.
- Clear the count and cooldown only when the milestone is closed, either by the factory or observed as missing from a successful listing of open release milestones. A merged archive PR followed by a failed closure keeps the count. Cancellation, quota pauses and ineligible milestones neither count nor clear.
- Log the count with the next attempt time.

## Risks / Trade-offs

A fixed external cause may wait up to one hour. Restarting the factory retries immediately.
