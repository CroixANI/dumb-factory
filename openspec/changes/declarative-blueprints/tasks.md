# Tasks

## 1. Definition and execution

- [ ] 1.1 Parse and validate the versioned JSON graph and named worker references. Test the documented fixture, duplicate keys, invalid references, unsupported versions and unreachable end. Run all `AGENTS.md` checks.
- [ ] 1.2 Implement pure transition selection and per-run budgets (depends on 1.1). Test loops, prose conflicting with typed outcomes, missing and ambiguous routes, cancellation and limit boundaries. Run all `AGENTS.md` checks.
- [ ] 1.3 Bind workers to embedded or overridden skills, model settings and built-in result contracts (depends on 1.1). Test each harness with local fixtures, malformed results, missing inputs and override isolation. Run all `AGENTS.md` checks.

## 2. Host integration

- [ ] 2.1 Wrap existing host actions and cancellable merge gates behind an allowlist (depends on 1.2). Test changed heads, conflicts, failed publication, missing approval, manual handoff and closed PRs with fake host calls. Run all `AGENTS.md` checks.
- [ ] 2.2 Wire opt-in configuration, execution, telemetry and cleanup into issue workers (depends on 1.3, 2.1). Test the default path, two independent slots and a complete review/fix loop with simulated harnesses. Run all `AGENTS.md` checks and cross-build with `CGO_ENABLED=0`.
- [ ] 2.3 After 2.2, update `docs/architecture.md` and `docs/open-factory-spec.md` with stage-to-harness routing and result validation. Document configuration and rollback in README and the setup and operations guides. Validate the example with the graph parser, check links and run all `AGENTS.md` checks.
