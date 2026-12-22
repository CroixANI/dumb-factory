package runner

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.ForbidImports(t, testdeps.ProductionOnly,
		"dumb-factory",
		"dumb-factory/internal/delivery",
		"dumb-factory/internal/factory",
		"dumb-factory/internal/git",
		"dumb-factory/internal/github",
		"dumb-factory/internal/release",
	)
}
