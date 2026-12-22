## Context

The root tests already run in short mode on Linux. A dependency check based on the active build graph would miss files excluded by build constraints.

## Decisions

Walk Go files and parse their import declarations with the Go parser. This covers tests, scripts, aliases and platform files without compiling each target. Compare decoded paths with the module path at a package boundary and the installed toolchain's `go list std` output. A dotless path alone proves nothing about package ownership. Exclude the toolchain's own vendored packages.

Read module metadata separately with `go mod edit -json`. Its parser handles grouped and indirect requirements without resolving dependencies. Run Go commands in disposable directories with workspace discovery, toolchain downloads and module fetching disabled. This keeps the checkout untouched and the Go CLI confined to tests.

## Risks

The standard package list follows the installed toolchain and its target. The supported desktop targets share the public packages used here. If support expands to a target with additional packages, include its standard package list in the test.
