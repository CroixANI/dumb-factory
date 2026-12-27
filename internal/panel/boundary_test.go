package panel

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.ForbidImports(t, testdeps.ProductionOnly,
		"dumb-factory/internal/dashboard",
		"dumb-factory/internal/delivery",
		"dumb-factory/internal/factory",
		"dumb-factory/internal/fleet",
		"dumb-factory/internal/git/...",
		"dumb-factory/internal/github",
		"dumb-factory/internal/hostcmd",
		"dumb-factory/internal/hub",
		"dumb-factory/internal/limits",
		"dumb-factory/internal/mcp",
		"dumb-factory/internal/release",
		"dumb-factory/internal/runner/...",
		"os/exec",
	)
}
