package delivery

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.ForbidImports(t, testdeps.ExceptExternalTests,
		"dumb-factory",
		"dumb-factory/internal/factory",
		"dumb-factory/internal/release",
	)
}
