## Decisions

Keep the order of checks in `DecideResume` visible. A promotion journal requires dedicated reconciliation before a record can enter ordinary recovery. An adopted legacy fix has its own proof path. A recorded approval on a held PR can require filtering the approval from history before proving the original handoff.

Keep `recordDecision` intact in its own file. Its phase switch uses the results of earlier checks on pushes, pending writes and repairs. Extracting individual branches would spread the order of refusals and the updates to the partial decision across more functions.

Group legacy decisions with checkpoint matching, technical handoff proofs with reconstruction of the original head, and held approvals with their readback. Both legacy and recorded handoffs use the same held approval history check. Separate evidence from PR comments and escalation markers from evidence about recorded effects and push chains.

## Verification

Compare every non-import declaration byte for byte with the original file, including the phase switch and refusal messages. Run the existing decision and recovery tests for legacy records, technical handoffs, held approvals, repaired heads and preserved fixes. The decision cases also check determinism and input preservation.
