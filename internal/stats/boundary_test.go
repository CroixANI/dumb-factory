package stats

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.ForbidImports(t, testdeps.ProductionOnly,
		"bufio", "io/...", "os/...", "net/...", "html/...", "syscall", "path/filepath", "log/...",
		"dumb-factory/internal/hub", "dumb-factory/internal/dashboard", "dumb-factory/internal/runner/...",
	)
}
