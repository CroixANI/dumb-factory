package testdeps

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
)

type Scope int

const (
	ProductionOnly Scope = iota
	ExceptExternalTests
	AllFiles
)

func ForbidImports(t *testing.T, scope Scope, forbidden ...string) {
	t.Helper()
	if err := checkImports(os.DirFS("."), scope, forbidden...); err != nil {
		t.Error(err)
	}
}

func checkImports(dir fs.FS, scope Scope, forbidden ...string) error {
	files, err := fs.Glob(dir, "*.go")
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("no Go files found")
	}
	fset := token.NewFileSet()
	var violations []error
	for _, file := range files {
		if scope == ProductionOnly && strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := fs.ReadFile(dir, file)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, file, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		pkg := f.Name.Name
		if scope == ExceptExternalTests && strings.HasSuffix(pkg, "_test") {
			continue
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: %w", fset.Position(imp.Pos()), err)
			}
			if forbiddenImport(path, forbidden) {
				violations = append(violations, fmt.Errorf("%s imports %s; %s must not depend on it", file, path, strings.TrimSuffix(pkg, "_test")))
			}
		}
	}
	return errors.Join(violations...)
}

func forbiddenImport(path string, patterns []string) bool {
	for _, pattern := range patterns {
		root, subtree := strings.CutSuffix(pattern, "/...")
		if path == root || subtree && strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return false
}
