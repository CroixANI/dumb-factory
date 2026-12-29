# Design

## Context

The same test binary can act as a fake agent or GitHub CLI outside the package directory. The stream decoders exercise record boundaries, malformed payloads and escaped strings.

## Goals / Non-Goals

Separate substantial data from assertions without changing test scenarios. Leave operational logging, short inline examples and programmatically generated stress inputs alone.

## Decisions

Embed static fixtures from test files only and pin line endings to LF. Preserve original bytes instead of reformatting JSON. Use standard text/template with named fields for large parameterized GitHub responses. Keep scenario values, including deliberately incomplete JSON fragments, in tests.

## Risks / Trade-offs

Moving fixtures can alter whitespace or lose placeholders. Compare the extracted data with the original literals and run the complete race suite, including subprocess tests. Check that the product dependency graph does not include fixture assets.
