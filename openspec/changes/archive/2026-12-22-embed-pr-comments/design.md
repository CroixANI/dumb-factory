# Design

## Context

Recovery matches visible GitHub review bodies and their markers. Whitespace, emoji, finding order and trailing line endings are part of the existing format.

## Goals / Non-Goals

Separate Markdown layout from decisions about publication. Leave historical parsers, markers, label names, reason constants and GitHub calls unchanged.

## Decisions

Follow the embedded prompt pattern using Go text/template in delivery. Parse trusted templates once, supply normalized fields as data and render into a fresh buffer per call. Keep commit validation, finding normalization and reason selection in Go. Pin template checkouts to LF.

## Risks / Trade-offs

The CI message has no trailing newline. Capture representative output from the existing formatters before migration, including literal template delimiters in user text. Compare complete strings and run the existing recovery tests.
