## Context

The root tests already run in short mode on Linux. A dependency check based on the active build graph would miss files excluded by build constraints.

## Decisions

Walk the tree before reading any source or module file. Reject symlinks named `go.mod` or ending in `.go` so they cannot hide a dependency or redirect reads outside the checkout. Parse imports across tests, scripts and platform files without compiling each target.

Assign each file to its nearest enclosing module. Allow imports and tools from that module's package directories and from `go list std`, excluding the toolchain's vendored packages. A workspace can supply `sample/shadow` from a sibling module without a `require` in `sample`. Checking for local source files closes that gap while allowing developers to keep a `go.work`. Go ignores file names starting with a dot or underscore during package discovery.

Read copies of module files with `go mod edit -json` to catch grouped and indirect requirements without resolving dependencies. An `exclude` only rules out a version. Run Go commands in disposable directories with workspace discovery, toolchain downloads and module fetching disabled. Use Go from the test toolchain's absolute root when available. Builds with `-trimpath` can omit that root, so fall back to the normal executable search on `PATH`.

## Risks

The standard package list follows the installed toolchain and its target. The supported desktop targets share the public packages used here. If support expands to a target with additional packages, include its standard package list in the test.
