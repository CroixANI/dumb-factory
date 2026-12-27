# Tasks

Ship in release/0.0.10. The task includes unit tests and the AGENTS.md checks with golangci-lint 2.16.0 and .golangci.yml.

## 1. Semantic merge repair

- [x] 1.1 Accept bounded edits to cleanly merged files, name the actual escalation cause and update the prompts and documentation. Test with real Git repositories: a conflict with a clean merge that does not compile, structural conflicts, a moving main, the repair budget, a quota pause and every refusal.
