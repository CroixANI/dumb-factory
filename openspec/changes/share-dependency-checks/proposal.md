## Why

Three dependency tests duplicate the same import scan. A change to one copy can silently leave the other packages with different coverage.

## What Changes

- Share the scan and test its file selection and diagnostics.
- Keep each package's test name, scope and forbidden imports in place.

## Capabilities

No behavior or dependency rules change.

## Impact

Only tests in runner, delivery and release use the new standard library helper.
