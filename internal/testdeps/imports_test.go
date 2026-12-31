package testdeps

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestImportScopes(t *testing.T) {
	files := fstest.MapFS{
		"a_linux.go":    {Data: []byte("package demo\nimport _ \"blocked\"")},
		"b_windows.go":  {Data: []byte("package demo\nimport alias `other`")},
		"c_test.go":     {Data: []byte("package demo\nimport . \"block\\x65d\"")},
		"d_test.go":     {Data: []byte("package demo_test\nimport \"blocked\"")},
		"ok.go":         {Data: []byte("package demo\nimport \"blocked/sub\"")},
		"sub/nested.go": {Data: []byte("package sub\nimport \"blocked\"")},
	}
	const production = "a_linux.go imports blocked; demo must not depend on it\n" +
		"b_windows.go imports other; demo must not depend on it"
	const internal = "\nc_test.go imports blocked; demo must not depend on it"
	const external = "\nd_test.go imports blocked; demo must not depend on it"

	for _, tc := range []struct {
		name  string
		scope Scope
		want  string
	}{
		{"production only", ProductionOnly, production},
		{"except external tests", ExceptExternalTests, production + internal},
		{"all files", AllFiles, production + internal + external},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkImports(files, tc.scope, "blocked", "other")
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

func TestProductionImportPatterns(t *testing.T) {
	files := fstest.MapFS{
		"ok.go":      {Data: []byte("package demo\nimport (\"net/url\"\n\"dumb-factory/internaltools\")")},
		"ok_test.go": {Data: []byte("package demo\nimport \"dumb-factory/internal/store\"")},
	}
	forbidden := []string{"dumb-factory/internal/...", "net", "os/..."}
	if err := checkImports(files, ProductionOnly, forbidden...); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"dumb-factory/internal/new/nested", "net", "os", "os/exec"} {
		files["bad.go"] = &fstest.MapFile{Data: []byte("package demo\nimport _ \"" + path + "\"")}
		err := checkImports(files, ProductionOnly, forbidden...)
		if err == nil || !strings.Contains(err.Error(), "bad.go imports "+path) {
			t.Errorf("expected violation for %s, got %v", path, err)
		}
	}
}

func TestAllowedInternalImports(t *testing.T) {
	files := fstest.MapFS{
		"ok.go":      {Data: []byte("package demo\nimport (\n\"os/exec\"\n\"dumb-factory/internal/store\"\n)")},
		"ok_test.go": {Data: []byte("package demo\nimport _ \"dumb-factory/internal/factory\"")},
	}
	if err := checkInternalImports(files, "dumb-factory/internal/store"); err != nil {
		t.Fatal(err)
	}

	files["a_linux.go"] = &fstest.MapFile{Data: []byte("//go:build linux\n\npackage demo\nimport _ \"dumb-factory/internal/store/nested\"")}
	files["b_windows.go"] = &fstest.MapFile{Data: []byte("//go:build windows\n\npackage demo\nimport _ \"dumb-factory/internal/new\"")}
	const want = "a_linux.go imports dumb-factory/internal/store/nested; it is not an allowed internal import of demo\n" +
		"b_windows.go imports dumb-factory/internal/new; it is not an allowed internal import of demo"
	err := checkInternalImports(files, "dumb-factory/internal/store")
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestImportScanErrors(t *testing.T) {
	files := fstest.MapFS{}
	if err := checkImports(files, AllFiles, "blocked"); err == nil || !strings.Contains(err.Error(), "no Go files") {
		t.Fatalf("empty directory: %v", err)
	}

	files["bad_test.go"] = &fstest.MapFile{Data: []byte("package demo_test\nimport (")}
	if err := checkImports(files, ProductionOnly, "blocked"); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []Scope{ExceptExternalTests, AllFiles} {
		if err := checkImports(files, scope, "blocked"); err == nil || !strings.Contains(err.Error(), "bad_test.go") {
			t.Errorf("scope %d: expected parse error for bad_test.go, got %v", scope, err)
		}
	}
}
