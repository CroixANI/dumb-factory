package shutdown

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.ForbidImports(t, testdeps.ProductionOnly,
		"dumb-factory/internal/...",
		"io/...",
		"log/...",
		"net/...",
		"os/...",
		"syscall",
	)
}
