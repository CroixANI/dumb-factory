package factory

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.AllowInternalImports(t,
		"dumb-factory/internal/config",
		"dumb-factory/internal/github",
		"dumb-factory/internal/launch",
		"dumb-factory/internal/readypr",
		"dumb-factory/internal/scheduling",
		"dumb-factory/internal/shutdown",
		"dumb-factory/internal/store",
	)
}
