# Design

## Context

The standard CI test job runs root tests in short and full modes. The repository already checks source comments this way. CLAUDE.md imports AGENTS.md.

## Goals / Non-Goals

Keep one English instruction source and catch recognizable regressions. Preserve ordinary Go strings, protocol fragments, parser inputs and Unicode test coverage.

## Decisions

Check script extensions, interpreter directives and direct shell calls in Go including tests. Inspect production Go string literals for multiline documents, template actions and recognizable query or schema text. Keep test expectations exempt from document checks. Use only the standard library. Embed the Feature closure comment with its exact separators and final byte.

## Risks / Trade-offs

Static checks cannot infer the intent of arbitrary dynamically assembled strings. Reviewers still check constructed content. Limit detection to specific patterns and test allowed examples alongside violations.
