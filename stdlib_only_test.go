package main

import (
	"encoding/json"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func dependencyGoOutput(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(),
		"GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local",
		"GOPROXY=off", "GONOPROXY=none", "GOSUMDB=off",
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return out
}

func standardPackages(t *testing.T) map[string]bool {
	t.Helper()
	out := dependencyGoOutput(t, t.TempDir(), "list", "std")
	packages := make(map[string]bool)
	for _, name := range strings.Fields(string(out)) {
		if !strings.HasPrefix(name, "vendor/") {
			packages[name] = true
		}
	}
	return packages
}

func allowedGoPackage(name, module string, std map[string]bool) bool {
	return std[name] || name == module || strings.HasPrefix(name, module+"/")
}

func moduleDependencies(t *testing.T, tree fs.FS, path string, std map[string]bool) (string, []string) {
	t.Helper()
	data, err := fs.ReadFile(tree, path)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), data, 0600); err != nil {
		t.Fatal(err)
	}
	type modulePath struct{ Path string }
	var mod struct {
		Module  modulePath
		Require []modulePath
		Replace []struct{ Old modulePath }
		Tool    []modulePath
	}
	out := dependencyGoOutput(t, dir, "mod", "edit", "-json")
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if mod.Module.Path == "" {
		t.Fatalf("%s: missing module path", path)
	}
	var violations []string
	for _, req := range mod.Require {
		violations = append(violations, path+": require "+req.Path)
	}
	for _, repl := range mod.Replace {
		violations = append(violations, path+": replace "+repl.Old.Path)
	}
	for _, tool := range mod.Tool {
		if !allowedGoPackage(tool.Path, mod.Module.Path, std) {
			violations = append(violations, path+": tool "+tool.Path)
		}
	}
	return mod.Module.Path, violations
}

func stdlibViolations(t *testing.T, tree fs.FS, std map[string]bool) []string {
	t.Helper()
	module, violations := moduleDependencies(t, tree, "go.mod", std)
	err := fs.WalkDir(tree, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return fs.SkipDir
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if entry.Name() == "go.mod" && path != "go.mod" {
			_, nested := moduleDependencies(t, tree, path, std)
			violations = append(violations, nested...)
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		src, err := fs.ReadFile(tree, path)
		if err != nil {
			return err
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if allowedGoPackage(name, module, std) {
				continue
			}
			line := set.PositionFor(spec.Pos(), false).Line
			violations = append(violations, fmt.Sprintf("%s:%d: import %q", path, line, name))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return violations
}

func TestStdlibOnly(t *testing.T) {
	for _, violation := range stdlibViolations(t, os.DirFS("."), standardPackages(t)) {
		t.Errorf("only standard and local Go packages allowed: %s", violation)
	}
}

func TestStdlibOnlyDetection(t *testing.T) {
	std := standardPackages(t)
	const mod = "module sample\n\ngo 1.21\n"
	type fixture struct {
		name, path, data, want string
	}
	cases := []fixture{
		{"allowed", "main.go", "package main\nimport (\n\"net/http\"\n_ \"sample/internal/app\"\n)", ""},
		{"external", "app.go", "package app\nimport \"example\\x2eorg/lib\"", `app.go:2: import "example.org/lib"`},
		{"vendored", "app.go", "package app\nimport \"vendor/golang.org/x/net/idna\"", `app.go:2: import "vendor/golang.org/x/net/idna"`},
		{"test", "internal/app/app_test.go", "package app_test\nimport alias \"example.org/test\"", `internal/app/app_test.go:2: import "example.org/test"`},
		{"script", "scripts/release/main.go", "package main\nimport _ \"thirdparty/lib\"", `scripts/release/main.go:2: import "thirdparty/lib"`},
		{"platform", "app_windows.go", "package app\nimport \"sample-extra/lib\"", `app_windows.go:2: import "sample-extra/lib"`},
		{"tagged", "tools.go", "//go:build tools\n\npackage tools\nimport \"example.org/tool\"", `tools.go:4: import "example.org/tool"`},
		{"cgo", "app.go", "package app\nimport \"C\"", `app.go:2: import "C"`},
		{"unused", "go.mod", mod + "require example.org/unused v1.0.0\n", "go.mod: require example.org/unused"},
		{"indirect", "go.mod", mod + "require (\nexample.org/dep v1.0.0 // indirect\n)\n", "go.mod: require example.org/dep"},
		{"replacement", "go.mod", mod + "replace example.org/dep => ./local\n", "go.mod: replace example.org/dep"},
		{"nested", "scripts/go.mod", mod + "require example.org/script v1.0.0\n", "scripts/go.mod: require example.org/script"},
	}
	if slices.Contains(build.Default.ReleaseTags, "go1.24") {
		cases = append(cases, fixture{"tool", "go.mod", mod + "tool example.org/tool\n", "go.mod: tool example.org/tool"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree := fstest.MapFS{"go.mod": {Data: []byte(mod)}}
			tree[tc.path] = &fstest.MapFile{Data: []byte(tc.data)}
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			if got := stdlibViolations(t, tree, std); !slices.Equal(got, want) {
				t.Fatalf("violations = %q, want %q", got, want)
			}
		})
	}
}
