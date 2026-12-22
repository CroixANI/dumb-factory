# Design

## Context

Tag creation, release creation and asset uploads can fail independently. A retry of the failed job can also reuse old preparation outputs.

## Goals / Non-Goals

Allow either trigger to resume from the verified commit. Keep CI, the build matrix and the factory's milestone handling intact.

## Decisions

- Pin checkout to the event SHA checked by full CI. Serialize the writer by tag across both triggers and read live state inside that job. Compare the peeled remote commit for annotated tags. Only a milestone with no release may create a missing tag, using a normal push.
- Use a runner-only Go helper so local tests can simulate Git and GitHub failures without credentials. List releases with pagination and write access to include drafts. Start with a draft, upload to its ID and publish by ID after checking the uploads. A replacement release under the same tag cannot receive an earlier run's files.
- Compare SHA-256 digests before extending a partial set. A matching filename alone cannot prove that the existing binary agrees with the checksum manifest. Preserve unrelated assets and never replace uploaded files.
- Only resume drafts owned by the Actions bot with the expected version title. A failed transfer can leave an empty `starter` that blocks uploading the same name. Recheck that placeholder by ID before deleting it. Recheck the release ID, tag and all six uploads before publishing the draft.

## Risks / Trade-offs

Rerun the original workflow at its recorded SHA if the default branch has advanced. A different toolchain can produce different bytes even for that SHA. An unverifiable partial set requires investigation. A complete published release needs no changes, even if a later build differs.
