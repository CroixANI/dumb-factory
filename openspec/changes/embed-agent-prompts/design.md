# Design

## Context

Delivery reads repository skills and adds the assignment. The runner can prepend host commit rules. ACP and AGY enforce byte budgets on complete prompts.

## Goals / Non-Goals

Preserve exact request bytes, including whitespace, quoting, retry context and optional sections. Keep the product version, skill selection, provider permissions, transport and published comments unchanged. The separate repo-init-and-embedded-skills plan owns future default skills.

## Decisions

Embed Markdown with Go embed and parse trusted templates once with text/template. Keep template inputs typed and execution local to each call so slots can render concurrently. Pass external text as values exactly once. Keep skill reads, dates, trimming, git commands, byte limits and retry policy in Go. Share the issue section and required-check instruction. Supply the CI limit from maxCIAttempts. Keep AGY evidence collection incremental to bound memory.

## Risks / Trade-offs

Whitespace or quoting changes can affect provider limits and requests. Capture expected output before conversion, pin resource line endings and compare exact bytes including template delimiters in input. Exercise provider paths and retain permission checks. Rebuild the binary to distribute edited resources.
