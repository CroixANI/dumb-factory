package git

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	t.Parallel()
	testdeps.AllowInternalImports(t,
		"dumb-factory/internal/config",
		"dumb-factory/internal/folderpath",
		"dumb-factory/internal/hostcmd",
		"dumb-factory/internal/repoid",
	)
}
