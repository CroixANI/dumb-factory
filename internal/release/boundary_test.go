package release

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.ForbidImports(t, testdeps.AllFiles,
		"dumb-factory",
		"dumb-factory/internal/factory",
	)
}
