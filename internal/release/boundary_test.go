package release

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"
)

// TestDependencyDirection checks that release stays above delivery and below
// the scheduler: neither its production files nor its internal tests may
// import internal/factory or the main package, so release can never own a
// slot. Tests that cross those packages belong to the root.
func TestDependencyDirection(t *testing.T) {
	forbidden := map[string]bool{
		"dumb-factory":                  true,
		"dumb-factory/internal/factory": true,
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
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if forbidden[path] {
				t.Errorf("%s imports %s; release must not depend on it", file, path)
			}
		}
	}
}
