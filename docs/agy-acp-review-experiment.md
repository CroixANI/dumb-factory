# Can Antigravity review a large local change from a short assignment?

On 2026-12-21, two live ACP runs found both seeded defects in a 1,561,110-byte patch without receiving the patch in the assignment. The existing factory rejected the same patch during evidence collection. This supports [one local ACP session per review attempt](../openspec/changes/archive/2026-12-22-antigravity-acp/design.md). It does not qualify unattended approval.

## Setup

- Linux, agy 1.6.1, gemini-4-neon, high effort, existing login. A disposable client launched `agy acp --sandbox`, created a session with a temporary stdio MCP server and selected plan mode. Each run had a fresh session. No GitHub PR or remote operations were needed.
- Disposable Git fixture with a local origin/main ref, a short review procedure and repository rules. The procedure allowed sampling generated test data and required inspection of the changed Go code. The final control included a tracked openspec/config.yaml required by the host. Adding this prerequisite to the base preserved a byte-identical diff.
- Introduce FromSeconds in interval.go and have Load in load.go pass milliseconds to it, multiplying the delay by 1,000. Add 52,000 CSV rows in testdata/sample.csv. Change the exclusive upper bound in window.go to inclusive. The latter changed line starts at byte offset 1,561,064 in the diff.
- Send only the local review instructions, tool constraints, references and pinned SHAs. Inspect session/update events, permission calls, MCP submissions, terminal usage, head and Git status. A temporary Go test overlay called the existing delivery prompt builder and runner verdict parser. The probe used a simplified skill and local tool, not the production adapter.

## Observations

| Run | Assignment bytes | Result |
| --- | ---: | --- |
| Deny permissions | 257 | A read of external host instructions was denied. The turn ended without a submission. |
| Restricted Git commands | 409 | Individual diffs succeeded. Denying git ls-files ended the turn without a submission. |
| Local inspection | 458 | Both defects found. One submit_review with request_changes. The open severity string allowed high on both findings. |
| Repeat with explicit severity enum and tracked config | 520 | Both defects found again at load.go:7 and window.go:5. A third minor comment concerned the same helper as the first defect. |

The headless builder failed with `agy review context exceeds 1048576 bytes` before CLI invocation. This locates a factory limit. The experiment did not measure a provider-side maximum, relative cost or headless model quality.

In the last run the client selected allow_once six times for git ls-files, a pinned diff summary, three per-file diffs and the scoped MCP call. File reads also completed without individual permission requests. The reviewer read the Go files and sampled CSV lines 1–20 and 51,990–52,000. The submission reached the server, the turn ended with end_turn and the existing parser accepted request_changes. HEAD and Git status remained unchanged.

Final ACP turn usage reported 26,903 input, 7,196 output, 73,629 cached read, 0 cached write, 5,853 thought and 107,728 total tokens. The final context update reported 24,398 used. Preserve provider counters without adding thought tokens again. A small assignment does not imply a small model bill.

## Reproducing the headless baseline offline

Run `go test -race -v -run TestAgyHeadless ./internal/delivery ./internal/runner`. The delivery test generates temporary Git commits with a milliseconds-to-seconds mismatch between `load.go` and `interval.go` and an inclusive comparison in the final hunk of `window.go`. CSV rows before that hunk set the size. Each fixture starts with the same short assignment. The measured size includes the rules, Git evidence and instructions added by the headless collector.

| Complete prompt size | Observed headless behavior |
| --- | --- |
| One byte below and exactly at the platform argv threshold | One inline prompt argument and empty stdin. The threshold is 120 KiB on Unix and 12 KiB on Windows. The runner test exercises the threshold of the current OS. |
| One byte above the argv threshold | The runner sends the complete prompt as one JSON user event on stdin. |
| 1 MiB minus one byte and exactly 1 MiB | Collection preserves the entire diff, including the final finding. The 1 MiB prompt fits the stdin transport. |
| 1 MiB plus one byte | Collection returns an empty prompt and the host size diagnostic before dispatch. |
| 1.25 MiB, also one byte below and above | Collection rejects the prompt. The generated Git diff still contains the final defect beyond its first MiB. |

The runner failure controls use a missing executable for spawn failure and an injected reader error for a failed stdin copy after spawn. Two fake CLI processes consume stdin and then reject the invocation. One reports an unsupported input flag, the other reports a model context-window error. Both produce exit errors with the diagnostic in the private transcript. These controls demonstrate where to look for each failure. Provider context capacity and defect detection require a live run.

## Release implications

- Keep the full patch out of the initial assignment. Use local reads, scoped permission decisions and one validated submission per attempt. Reject unknown severities at the MCP boundary.
- A denial can still end in end_turn. Require a valid verdict separately. Callback logs alone cannot establish read-only isolation.
- Neither successful run read the entire CSV. A sampled file cannot count as fully inspected for automatic approval. Preserve actionable requests for changes.
- Before enabling approval, test a clean control, missing and truncated evidence, real skill instructions, cancellation, stale revisions, simultaneous slots and write isolation. This fixture contains mostly generated data and says little about a similarly sized code-only diff.
