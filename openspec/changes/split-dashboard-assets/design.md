# Design

## Context

The static file and live HTTP response share one HTML template. Both localize timestamps. Only the server page refreshes its snapshot and countdowns.

## Goals / Non-Goals

Make CSS and JavaScript separately editable without a frontend build, runtime file reads, external requests for assets or changes to the content security policy.

## Decisions

Embed the HTML and assets in the Go binary and parse them together with html/template. Invoke asset templates without page data. Keep the script wrapper and live condition in HTML so refresh code can reuse the local timestamp function. Use LF checkout for all parts.

## Risks / Trade-offs

Template boundaries can alter whitespace or script scope. Compare old and new rendered output in both modes and assert that the shared assets appear once, before live code, with polling absent offline. Keep contextual escaping and the existing source checks.
