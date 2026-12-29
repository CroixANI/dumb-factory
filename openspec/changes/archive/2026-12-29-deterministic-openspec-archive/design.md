# Design

## Context

The milestone reconciler discovers active changes on a verified main revision. Delivery asks the archive skill to sync requirements, move directories and run project checks. The host verifies edits and publishes the archive PR.

The audit at `88c336a` found 42 archived changes in 15 archive commits. Seventeen changes had no deltas. Forty retained all source file contents. Two batches touched a shared capability. A preliminary block comparison found seven differences out of 186 operations. These counts describe the inputs and Git history. Replay will establish which batches the planner can reproduce.

## Goals / Non-Goals

Phase 2A delivers a pure Go package and offline replay fixtures. The plan describes the exact edits a later caller can verify. Phase 2B will decide how to collect a pinned Git snapshot, run checks, write a commit and publish a PR.

## Decisions

### Plan from a complete snapshot

Pass an immutable inventory containing a source revision, an explicit calendar date, selected change names, and complete tree entries and bytes for their source directories, matching destinations and affected specs. The snapshot contract distinguishes confirmed absence from unavailable data. The caller supplies raw Git blob bytes and tree modes. The planner uses no clock, filesystem, Git process or network. A reviewable plan contains the revision and date, sorted edits with expected before and after bytes and modes, and structured notices. A move expands to a removal and an addition.

Include complete immediate-child inventories with names and modes for `openspec/`, `openspec/changes/`, `openspec/changes/archive/`, `openspec/specs/` and each affected capability directory. Supply the complete selected source trees. Record missing directories explicitly. Check case aliases in each traversed directory before interpreting an exact lookup as absent. Change names match `[a-z0-9][a-z0-9-]*`. The collision check uses the exact destination `archive/YYYY-MM-DD-<name>` and its case aliases. An older archive of the same name can coexist with a new active change. Allow regular metadata such as `.openspec.yaml` and `.gitkeep`. Preserve regular file modes `100644` and `100755` on moves.

Validate relative paths using slash-separated components. Reject traversal, unsafe or protected components, symlinks, gitlinks, collisions including case aliases, and file-directory conflicts. Define conservative portable destination names and reject ambiguous path representations. Treat unavailable data, unsafe paths and existing destinations as invalid inputs. Use fixed work limits and apply the existing host limit of 512 edit paths to the complete plan. Classify a supported input that exceeds a work limit as unsupported. Detect invalid state before returning an applicable plan.

### Parse a defined subset

Use a line scanner with byte offsets and a deliberate subset of Markdown. Track backtick and tilde fences so headings inside code remain data. Require unambiguous top-level sections, unique requirement names after trimming whitespace, and scenario headings. Reject ambiguous structures instead of interpreting them. Preserve unchanged byte spans and archived file bytes. For existing specs preserve their line ending convention and final newline state. Normalize only newly inserted or replaced blocks to the destination convention. Use the delta convention for new specs. Treat mixed or ambiguous line endings as unsupported.

Treat a delta H1 as a title. In a main spec, preserve unrelated H2 sections such as Design rationale, with section boundaries ending at the next H2 or EOF. Read only the requirement name from REMOVED blocks. Require scenarios in ADDED and MODIFIED blocks and in the final Requirements section. Parse RENAMED as adjacent `- FROM:` and `- TO:` lines with backtick-quoted requirement headings. Reject BOM, NUL and invalid UTF-8 in parsed Markdown. Report top-level unchecked task list items outside fences with their source line numbers.

Trim trailing blank lines from each incoming requirement block. MODIFIED keeps the replaced block's trailing blank lines. ADDED inserts each block after the last nonblank line in Requirements with one blank line as separator, preserving the section's trailing whitespace. Add a line terminator where needed to join blocks and restore the original end-of-file newline state for existing specs. For a new spec emit `# <capability> Specification`, Purpose and Requirements in that order, with one blank line between structural elements and between requirement blocks and a final newline.

For existing specs, append ADDED blocks, replace entire MODIFIED blocks in place, remove REMOVED blocks and rename only the RENAMED heading. Apply RENAMED before MODIFIED. The same change may rename and then modify that requirement. Reject missing targets, duplicate additions, rename collisions and incompatible operations. For new specs require explicit Purpose and ADDED blocks. An explicit Purpose in a delta for an existing capability can be accepted when identical to the existing Purpose. A different Purpose requires interpretation.

Sort unique change names as milestone discovery does. Allow multiple changes to touch a capability when the affected requirements are disjoint. Reserve both source and destination names of a rename. Reject interdependent or overlapping operations across changes and competing creation of a capability. Keep unchecked tasks unchanged and include their source path and line in the plan notices. Confirmed missing sources produce a notice. A batch that produces no edits has an explicit no-work result.

Treat a removal and addition of the same name in one delta as conflicting. The planner reports unsupported when the skill would replace a requirement through ADDED, interpret MODIFIED as ADDED for a new capability, or infer a missing Purpose. Skip identical spec writes with a notice. Validate every resulting affected spec, including retained blocks. Require the canonical H1, one nonempty Purpose and one Requirements section with unique requirements and scenarios, and reject delta section headings outside fences. A pre-existing structural defect in a retained block makes the batch unsupported.

### Replay historic batches offline

Pin fixtures to the parents and results of archive commits. Include a move-only batch, a normal milestone archive, shared capabilities, a changed checklist and rewritten requirements. Keep selected inputs in package-local testdata with source provenance and preserve relevant bytes. Compare output modes and bytes and list each intentional mismatch or unsupported input. Exercise RENAMED with synthetic fixtures because the audited history has no example. Use the replay report to inform any future rollout.

Compare changes under `openspec/` and report out-of-scope historical edits separately. Use a manifest for Git modes and build CRLF samples in Go. Test REMOVED with a synthetic exact-match fixture as well as the historical batch that includes manual edits.

### Decisions for Phase 2B

Introduce runtime wiring in a later change. Start with comparison against the existing coder workflow. Compare the planned files with the actual archive edits at the same revision. Before enabling automatic publication, define isolated execution of required project checks, explicit authorization for the host action and revalidation of the milestone, revision and existing archive PR. Preserve human merge and the existing post-merge milestone check. Handle unsafe or stale state with a stop or fresh plan. A future fallback for unsupported input must pass the existing archive authorization and must start from a verified clean state.

## Risks / Trade-offs

Strict parsing and collision checks reduce initial coverage and make unsupported cases reproducible. Historical results sometimes contain manual acceptance or rewritten requirements, so byte differences need classification rather than automatic acceptance. Project-wide strict OpenSpec validation at the audited revision reports existing warnings in `fleet-hub` and `progress-dashboard`. Planner validation covers its own inputs and outputs.
