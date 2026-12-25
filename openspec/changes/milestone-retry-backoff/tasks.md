# Tasks

Ship in release/0.0.10. The task includes unit tests and the AGENTS.md checks with golangci-lint 2.16.0 and .golangci.yml.

## 1. Retry delay

- [x] 1.1 Grow the milestone cooldown after consecutive failures and document it. Test with a controlled clock: doubling, the one hour cap, 100 consecutive failures without overflow, a poll interval above the cap, reset after closure by the factory or by hand, unchanged state after a listing failure, no reset after a merged archive whose closure fails, independent milestones and unchanged cancellation handling.
