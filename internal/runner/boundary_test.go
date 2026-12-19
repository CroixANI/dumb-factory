package runner

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestDependencyDirection keeps runner limited to agent operations: its
// production files must not import the Git, GitHub or delivery packages.
// Publication, verification and PR policy live in internal/delivery.
func TestDependencyDirection(t *testing.T) {
	forbidden := map[string]bool{
		"dumb-factory":                   true,
		"dumb-factory/internal/delivery": true,
		"dumb-factory/internal/factory":  true,
		"dumb-factory/internal/git":      true,
		"dumb-factory/internal/github":   true,
		"dumb-factory/internal/release":  true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files found: %v", err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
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
				t.Errorf("%s imports %s; runner must not depend on it", file, path)
			}
		}
	}
}
