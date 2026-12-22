# Design

## Context

The client sends GraphQL to gh. Four fixed operations reuse PR identity or eligibility selections. Issue pagination chooses between two connection names. The closing read combines eligibility with optional events and validated comment IDs.

## Goals / Non-Goals

Keep request bytes stable across platforms, including whitespace, aliases, limits and variable names. Preserve response decoding and existing validation. Leave REST paths, CLI field lists and agent prompts alone.

## Decisions

Use go:embed for static documents and text/template for composition. Parse only trusted resources once, render fixed combinations once and use a local builder for each dynamic request. Keep shared selections in one place. Preserve GraphQL variables, restrict connection names to the existing callers and quote node IDs as before. Pin LF checkout for all resources.

## Risks / Trade-offs

An omitted field can break a later admission or recovery decision. Compare all variants with the original implementation before committing. Keep focused tests for branches and reuse the client protocol tests. Editing a query requires rebuilding the single binary.
