# Tasks

Each task is one pull request. Add offline unit tests and run the checks in AGENTS.md.

## 1. Read and transform documents

- [ ] 1.1 Define the snapshot, plan and diagnostic types and parse main specs into byte spans. Test fences, unique headings, scenario recognition, CRLF, missing final newline and unsupported syntax.
- [ ] 1.2 Blocked by 1.1. Parse delta sections and exact requirement targets. Test all four operations, duplicate sections, malformed rename pairs and unsupported headings.
- [ ] 1.3 Blocked by 1.2. Apply operations to one capability and validate the resulting document. Test new capabilities, rename followed by modify, missing targets, collisions and byte preservation for untouched content.

## 2. Build and verify plans

- [ ] 2.1 Blocked by 1.1. Build the archive move plan from a complete inventory. Test unsafe modes and paths, destination collisions, absence versus unavailable data, unchecked tasks and byte-preserving moves.
- [ ] 2.2 Blocked by 1.3 and 2.1. Combine spec edits and moves in deterministic order. Test disjoint changes to one capability, overlapping operations, shared creation, no-work batches and identical output across input permutations.
- [ ] 2.3 Blocked by 2.2. Enforce final batch validation and resource limits with no applicable edits on failure. Test cross-file inconsistency, the 512-path boundary, invalid-state classification and late failure after a valid first delta.

## 3. Replay historical archives

- [ ] 3.1 Blocked by 2.3. Add offline replay fixtures with parent and archive commit provenance. Cover move-only changes, a regular spec sync, shared capabilities, a changed checklist and rewritten requirements. Record exact matches and explain differences. Keep fixture bytes reproducible and apply no plans to the live checkout.
