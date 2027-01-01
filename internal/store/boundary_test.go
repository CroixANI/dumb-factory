package store

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.AllowInternalImports(t,
		"dumb-factory/internal/atomicfile",
		"dumb-factory/internal/folderpath",
		"dumb-factory/internal/repoid",
		"dumb-factory/internal/runner",
	)
	testdeps.ForbidImports(t, testdeps.ProductionOnly, "os/exec")
}
