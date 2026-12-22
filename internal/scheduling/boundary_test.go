package scheduling

import (
	"testing"

	"dumb-factory/internal/testdeps"
)

func TestDependencyDirection(t *testing.T) {
	testdeps.ForbidImports(t, testdeps.ProductionOnly,
		"dumb-factory/internal/...",
		"io/...",
		"log",
		"log/slog",
		"net",
		"net/http/...",
		"net/rpc/...",
		"net/smtp",
		"os/...",
		"syscall",
	)
}
