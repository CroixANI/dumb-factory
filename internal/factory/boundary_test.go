package factory

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.ForbidImports(t, testdeps.ProductionOnly,
		"dumb-factory/internal/delivery",
		"dumb-factory/internal/release",
	)
}
