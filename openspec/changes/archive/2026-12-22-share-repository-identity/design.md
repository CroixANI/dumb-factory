## Context

Configuration cannot depend on the store because the store uses runner types and the runner imports configuration. Git and GitHub both parse paths for repositories that may never own local state.

## Goals / Non-Goals

Share identical checks in a pure `internal/repoid` package. Keep configuration loading, filesystem safeguards, origin verification and resume authorization in their current packages.

## Decisions

Split at the first slash without rewriting either component. An extra slash remains visible to the name check. Startup diagnoses missing components directly. Resume passes them through to the store so it can report the same lock error as before. Both commands still verify the original configured spelling against the checkout after acquiring or observing the lock.

Setup trims the input line and preserves case. The store trims and lowercases each component before validation and uses separate directories for the owner and name. Review markers lowercase the identity without trimming. Sharing only the component rules prevents padded or non-ASCII input from gaining acceptance in setup through store normalization.

Owners allow 1–39 ASCII letters, digits, underscores or hyphens, with no hyphen at either end. Names allow 1–100 of the same characters plus internal dots. Git and GitHub paths allow dots in either component and have no such length limits. They still reject empty components, separators, `.` and `..`. Applying the local rules to these paths would reject existing remotes such as `org/.github`. Only the Git adapter interprets remote schemes, SCP users and the `.git` suffix.

## Risks / Trade-offs

Moving validation can change which error surfaces first or which lock a clone takes. Exercise malformed configurations in both CLI modes and pin case, whitespace, character limits, path layout and remote parsing in contract tests.
