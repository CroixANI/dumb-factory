# Design

## Context

The first-run prompts use a buffered reader. A read can return partial data alongside an error.

## Goals / Non-Goals

Keep setup retryable after input failure. Leave file persistence, existing configurations and numeric range checks unchanged.

## Decisions

Check the read error before trimming each answer. A submitted blank line can select a default. EOF cannot confirm that choice. Stop at the first error so an interactive user sees which prompt failed.

Apply the repository component rules used for the local lock while preserving input case. Setup cannot import the store because the store depends on the runner, which imports configuration. Validate locally without accessing the network or creating state directories.

## Risks / Trade-offs

Piped input must end the slots answer with a newline. Test repository boundaries alongside accepted names to catch drift from the lock rules.
