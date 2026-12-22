## Decisions

Keep the target table in the existing release helper. Its read-only `targets` command prints the Go OS and architecture. Supplying a validated version adds the same filename the publisher expects, including the Windows extension. This keeps naming in one place without a parser, generated files or new dependencies.

Both workflows use release build order. CI previously built the two macOS targets in reverse order, but each build is independent and consumes no output from the previous one. Sort the expected filenames before hashing and uploading so a retry produces the same manifest bytes for identical binaries. Deriving names from the table also makes a missing binary an error even if the output directory contains unrelated files.

Capture the helper output before each build loop so a failed command stops the step. The workflows retain their different package selection and flags. Only the existing publication step needs the GitHub token.

## Risks

A shared mistake could affect all three consumers. Compare both command outputs with independent expectations and keep the publication fixture independent of the table and filename function.
