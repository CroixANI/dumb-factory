package delivery

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestDependencyDirection checks that delivery stays below the scheduler and
// the release code: neither its production files nor its internal tests may
// import internal/factory, internal/release or the main package. Tests that
// cross those packages belong to the root or to the external test package
// delivery_test.
func TestDependencyDirection(t *testing.T) {
	forbidden := map[string]bool{
		"dumb-factory":                  true,
		"dumb-factory/internal/factory": true,
		"dumb-factory/internal/release": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files found: %v", err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(f.Name.Name, "_test") {
			continue // external test package: may import factory
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if forbidden[path] {
				t.Errorf("%s imports %s; delivery must not depend on it", file, path)
			}
		}
	}
}
