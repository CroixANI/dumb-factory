## Automated review — round 1/3

**Reviewer:** antigravity
**Reviewed commit:** `aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa`
**Verdict:** ❌ request_changes

### Summary

The change does what the issue asks, but a few details need work.

- Most points are minor.
- Two are suggestions.

### Findings (5)

- **minor** `internal/example/service.go:42` — Wrap the error with the name of the operation.
- **minor** `internal/example/service.go:77` — Close the response body on every path.
- **minor** `README.md` — The new option is missing from the usage section.
- **suggestion** `internal/example/service_test.go:15` — Add a table case for an empty input.
- **suggestion** `general` — Consider documenting the retry limit.
