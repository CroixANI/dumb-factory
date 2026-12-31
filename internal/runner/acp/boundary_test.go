package acp

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.AllowInternalImports(t,
		"dumb-factory/internal/git",
		"dumb-factory/internal/hostcmd",
		"dumb-factory/internal/jsonwire",
		"dumb-factory/internal/launch",
		"dumb-factory/internal/prompts",
		"dumb-factory/internal/runner",
		"dumb-factory/internal/shutdown",
		"dumb-factory/internal/store",
	)
}
