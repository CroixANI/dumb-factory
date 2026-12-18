# Design

## Context

The local factory owns slots and worktrees. Existing adapters accept prompts and return structured results. The [reference mapping](../../../docs/open-factory-spec.md) distinguishes our JSON format from Warp's YAML and semantic routing.

## Goals / Non-Goals

Support flat, bounded graphs with explicit data flow, stage-level worker selection and human checkpoints. Preserve normal operation without a blueprint. Defer nested scopes, imported graphs, free-form expressions, arbitrary commands, custom schemas and remote orchestration.

## Decisions

1. **Selection.** An optional user configuration field `blueprint_path` selects a local JSON file relative to the configuration directory. Resolve once before dispatch. Pin its validated definition for the run. Never auto-execute a graph from an issue or an untrusted PR checkout. Keep the existing scheduler, archive policy and slot limits.
2. **Format.** Use the [version 1 example](../../../docs/open-factory-spec.md#example) as a fixture. Decode with `encoding/json`, checking duplicate keys, exact names and trailing data. Resolve all references, including skills and host actions. Validate reachability and a positive finite stage budget before side effects. Keep review and conflict budgets independent and enforce whichever limit is reached first.
3. **Workers.** Resolve harness, model and effort from stage overrides, named worker, then configured role defaults. Honor explicitly selected providers without borrowing a different provider's binary or credentials. Pass only declared inputs and host context. A worker is a role, independent of slot and harness process. No session continuity is assumed.
4. **Results.** Bind each agent stage to a built-in contract. Adapters encode the expected schema in their supported transport. Go validates required fields, types and allowed values before exposing a result. Pass validated findings to the fix stage. Choose exactly one matching route. Text in prompts, findings and `when` cannot select a destination. Invalid output, missing context or budget exhaustion stop execution and use the existing safe failure or escalation path.
5. **Authority.** Dispatch host actions through a closed registry. Reuse checkout, PR identity, current head, conflict, Draft and review checks, including invalidation after pushes. No action may merge, enable auto-merge or waive required checks. A human gate watches the identified PR for merge or close using existing cancellable monitoring. A close without merge is unsuccessful. Manual escalation leaves a Draft and releases the slot.
6. **Observability.** Attach blueprint, stage, worker and attempt to existing telemetry. Record host actions and gate outcomes without inventing agent costs. Preserve cancellation, cleanup and batch exit semantics.

## Risks / Trade-offs

- A structurally valid graph can request an unsafe operation. Check action preconditions again at execution time and refuse unsafe transitions.
- Cycles may consume the entire budget. Count every stage entry, including repairs. A waiting gate consumes one entry and remains cancellable.
- Configuration drift can change future runs. Log the selected blueprint ID and version at startup.

## Migration Plan

Ship opt-in. Removing `blueprint_path` restores the existing workflow on the next launch. Existing configurations and files need no conversion.
