# Design

## Context

The runner passes schemas in CLI arguments, writes temporary schema files for Codex and advertises MCP input schemas. Submission validation also consumes those documents.

## Goals / Non-Goals

Keep byte-for-byte compatibility for all six schemas. Preserve provider selection, argument order, temporary file handling and result validation. Keep the product version unchanged.

## Decisions

Embed complete JSON files using Go embed. Compact each once with encoding/json at package initialization. Compact preserves property order and removes formatting whitespace without decoding into unordered maps. Invalid embedded data is a build defect and must fail tests. Complete documents allow direct inspection and avoid introducing a template language into JSON.

## Risks / Trade-offs

Separate documents duplicate shared definitions. Test their agreement while allowing the stricter required keys, host file list, closed submission objects and MCP severity enum. Compare old and new compact strings during migration. Keep the existing harness and submission tests for end-to-end coverage of schema selection.
