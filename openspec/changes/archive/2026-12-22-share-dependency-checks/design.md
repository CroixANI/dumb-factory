## Decisions

Keep the forbidden paths and scope in each package's `TestDependencyDirection` so changes to a policy remain visible beside its code. Share the scan in `internal/testdeps`. Enumerate local `*.go` files directly because build selection would hide imports for other platforms. Parse only imports and compare decoded paths exactly so aliases, raw strings and escapes cannot hide a dependency.

Runner skips `_test.go` before parsing. Delivery checks the declared package name for the `_test` suffix because its own tests must follow the production rule. Release includes external tests too. Exercise all three scopes against the same files to catch accidental changes to these distinctions.
