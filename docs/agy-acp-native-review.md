# Native Antigravity ACP review checks

On 2026-12-22 a supervised Linux run used Antigravity CLI 1.6.1, Gemini Neon High and the existing login. This follows the [earlier experiment](agy-acp-review-experiment.md). The factory starts the configured binary with `acp --sandbox --include-default-customizations=false` and confirms plan mode through ACP. The harness owns sandbox enforcement. Native reads occurred without permission callbacks. The factory gives those reads no credit toward approval. It checks the complete output of authorized Git calls against pinned Git data, validates one scoped MCP submission and rechecks the checkout before accepting a verdict.

## Method

The live checks ran outside CI. A temporary Go test overlay reused the delivery fixture, assignment builder, native launcher, ACP client, inventory and result gate. The MCP server command pointed at a separately built copy of the factory because the Go test executable has no MCP entry point. The probe logged outcomes locally and did not publish reviews. No changes to global settings were needed.

Use `generateHeadlessFixture(t, 1280<<10)` with a disposable local origin/main ref. For the control, convert the input with `time.Duration(milliseconds) * time.Millisecond` and restore the strict upper bound. Keep the CSV unchanged. For the small control, use `reviewFixture` and check the one-line sample change. The probe explicitly requested pinned Git commands for both instructions and the diff in the small control.

## Observations

| Case | Outcome | Reported total tokens |
| --- | --- | ---: |
| Large seeded change | Accepted one request for changes. The model found both the unit mismatch in load.go and the exclusive bound error in window.go. It also suggested adding tests. | 354,446 |
| Small clean change | Accepted one approval after verifying both required documents and the complete diff. | 99,928 |
| Large corrected change | The probe reached its 180-second deadline. No verdict was accepted. | Unknown |
| Large corrected change, second attempt | With a six-minute ceiling and explicit instructions to sample only the generated CSV, the model submitted approval without findings in 77 seconds. The host rejected it with `incomplete ACP inspection` because the CSV diff was missing. | 172,172 |
| Explicit cancellation | Canceled after nine seconds during the prompt. No verdict was accepted. The probe finished in 9.34 seconds. | Unknown |

All listed checkouts passed verification after the run. The counters are per attempt. Missing final usage is unknown. Exploratory calls during development also exposed a denied compound command, native settings notifications and the native submission format. The table excludes those calls and does not estimate a bill.

## Offline regression checks

Run `go test -race ./internal/runner/acp ./internal/delivery`. These tests use local peers and synthetic repositories. They require no paid calls. Headless remains the default. Keep a Draft for incomplete evidence even if the model submits approval.
