# Open Factory Spec and dumb-factory

**Design reference for planned releases.** We reviewed Warp's [Open Factory Spec v0.2.0](https://github.com/warpdotdev/open-factory-spec/blob/b1eb020dfc8de1c475c6bfdc8d2a9b6274370785/SPEC.md) at commit `b1eb020`. We borrow its vocabulary and graph structure. This document makes no claim of runtime or file compatibility. The factory has no dependency on Warp, its schemas or a hosted service.

[OpenSpec](../openspec/) tracks changes to this project. Open Factory Spec describes how to organize workers and workflows. A target repository can use our planned default workflow without either tool.

## Mapping

| Warp concept | Local interpretation |
| --- | --- |
| Factory and foreman | One Go process coordinates a repository. Each slot runs its own graph and counters. |
| Blueprint | A named JSON graph with a version, one entry point and a finite execution budget. |
| Worker | A named role with harness, model and effort settings. Several workers may use one harness. |
| Skill | Reusable Markdown loaded directly by the host. A built-in skill needs no discovery metadata or files in the target checkout. |
| Stage | One agent invocation, one approved host operation or one human checkpoint. |
| Inputs and outputs | Explicit context and a Go-validated result contract. Prose documents the intent. |
| Transition | A fixed target or a unique match on validated fields. |
| Gate | A pause for a human decision. The initial gate waits for a human to merge or close a PR. |
| `setupCommands` | `repository.setup_commands` in the factory configuration, shipped in 0.0.12. The host runs them in each new worktree of issue work. |

The [`repository` block](tool-setup.md#repository-commands) follows the name and purpose of `setupCommands`. Each entry is an argument array that the host starts without a shell, not a shell string. Open Factory Spec has no field for checks. `repository.checks` is a local field, and in a blueprint the [host check step](operations.md#host-check-step) is a host action, not an agent stage. The commands come only from the configuration file that the operator selects, never from a blueprint or the target checkout.

Warp's [blueprints](https://github.com/warpdotdev/open-factory-spec/blob/b1eb020dfc8de1c475c6bfdc8d2a9b6274370785/docs/blueprints.md) let the enclosing worker evaluate natural-language conditions. In our engine, Go selects the next stage. A reviewer can describe a fix but cannot choose an arbitrary host command. The scheduler still owns issue selection, worktrees, cancellation and cleanup.

## Example

Proposed local JSON for a task with automated review. The user selects a file through `blueprint_path`. The two worker names inherit the corresponding configured roles. The stage budget bounds the whole graph. Existing review and conflict limits can stop it earlier.

```json
{
  "version": 1,
  "id": "reviewed-issue",
  "max_steps": 24,
  "workers": {
    "author": { "role": "coder" },
    "inspector": { "role": "reviewer" }
  },
  "blueprint": {
    "worker": "foreman",
    "start": { "to": "implement" },
    "stages": {
      "implement": {
        "worker": "author",
        "prompt": "Implement the selected issue.",
        "x-dumb-factory": { "skill": "implement-issue", "contract": "coder.v1" },
        "to": "publish"
      },
      "publish": {
        "worker": "foreman",
        "prompt": "Verify the checkout and publish a Draft.",
        "x-dumb-factory": { "action": "publish-draft" },
        "to": "review"
      },
      "review": {
        "worker": "inspector",
        "prompt": "Review the verified Draft head.",
        "outputs": "Verdict and findings for this commit.",
        "x-dumb-factory": { "skill": "review-pr", "contract": "review.v1" },
        "to": [
          { "stage": "ready", "when": "Approved.", "x-dumb-factory": { "verdict": "approve" } },
          { "stage": "fix", "when": "Changes requested.", "x-dumb-factory": { "verdict": "request_changes" } }
        ]
      },
      "fix": {
        "worker": "author",
        "prompt": "Address the review findings on this branch.",
        "x-dumb-factory": { "skill": "fix-review", "contract": "coder.v1", "inputs": ["review.comments"] },
        "to": "push"
      },
      "push": {
        "worker": "foreman",
        "prompt": "Verify and push fixes.",
        "x-dumb-factory": { "action": "push-fixes" },
        "to": "review"
      },
      "ready": {
        "worker": "foreman",
        "prompt": "Recheck the approved head before Ready.",
        "x-dumb-factory": { "action": "mark-ready" },
        "to": "wait"
      },
      "wait": {
        "worker": "foreman",
        "prompt": "Wait for a human merge decision.",
        "x-dumb-factory": { "gate": "human-merge" },
        "to": "end"
      }
    }
  }
}
```

### How to read the graph

- **Agent.** The host combines the skill, stage prompt and allowed context. A successful `coder.v1` result permits the next check. A failed coder stops the run. The review adapter returns `review.v1` with `verdict`, `summary` and `comments`. A malformed response cannot authorize publication.
- **Transition.** The host matches `x-dumb-factory.verdict`. If a summary says “approve” but the verdict is `request_changes`, the next stage is `fix`. A new push invalidates approval. An exhausted budget leaves an unresolved Draft for human review.
- **Host and gate.** Go dispatches the named action or gate directly. The prompt describes it for readers. The engine checks identity, head SHA and mergeability at the existing checkpoints. No graph can enable auto-merge or merge a PR. A close without merge is unsuccessful.

## Compatibility boundary

The upstream [factory schema](https://github.com/warpdotdev/open-factory-spec/blob/b1eb020dfc8de1c475c6bfdc8d2a9b6274370785/schemas/factory.schema.json) permits namespaced `x-` fields. That lets us annotate a familiar graph shape. An upstream runtime can ignore their meaning. Never rely on one to enforce our host actions, gates or typed routes.

Our outer JSON envelope, Go foreman, stage-level gate and built-in contracts are local conventions. We do not load a Warp `factory.yaml`, resolve its worker tree, evaluate prose, or promise shared agent conversations. We use `encoding/json` and typed Go checks. New upstream revisions require a deliberate review of the mapping and examples.

## Adoption

- [0.0.6 — telemetry](../openspec/changes/archive/2026-12-18-progress-and-cost-dashboard/design.md) records identifiers even for the current fixed workflow.
- [0.0.12 — embedded skills](../openspec/changes/archive/2026-12-30-repo-init-and-embedded-skills/design.md) separates workers, procedures and result contracts without scaffolding, and adds repository setup commands and host checks.
- [0.1.0 — declarative blueprints](../openspec/changes/declarative-blueprints/design.md) adds opt-in local execution. Existing configurations retain the default workflow.

Nested blueprints, scorers and benchmarks are future research topics. Cloud runners, remote imports, hooks, webhooks and secret provisioning are outside this plan.
