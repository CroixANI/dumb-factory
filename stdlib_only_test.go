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
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func dependencyGoBinary(root string) string {
	if !filepath.IsAbs(root) {
		return "go"
	}
	return filepath.Join(root, "bin", "go")
}

func dependencyGoOutput(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(dependencyGoBinary(runtime.GOROOT()), args...)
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

func moduleViolations(t *testing.T, tree fs.FS, dir string, files []string, std map[string]bool) []string {
	t.Helper()
	manifest := path.Join(dir, "go.mod")
	data, err := fs.ReadFile(tree, manifest)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "go.mod"), data, 0600); err != nil {
		t.Fatal(err)
	}
	type modulePath struct{ Path string }
	var mod struct {
		Module  modulePath
		Require []modulePath
		Replace []struct{ Old modulePath }
		Tool    []modulePath
	}
	out := dependencyGoOutput(t, tmp, "mod", "edit", "-json")
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatalf("%s: %v", manifest, err)
	}
	if mod.Module.Path == "" {
		t.Fatalf("%s: missing module path", manifest)
	}
	var violations []string
	for _, req := range mod.Require {
		violations = append(violations, manifest+": require "+req.Path)
	}
	for _, repl := range mod.Replace {
		violations = append(violations, manifest+": replace "+repl.Old.Path)
	}
	local := make(map[string]bool)
	for _, file := range files {
		base := path.Base(file)
		if !strings.HasPrefix(base, "_") && !strings.HasPrefix(base, ".") {
			relative := strings.TrimPrefix(file, dir+"/")
			local[path.Join(mod.Module.Path, path.Dir(relative))] = true
		}
	}
	for _, tool := range mod.Tool {
		if !std[tool.Path] && !local[tool.Path] {
			violations = append(violations, manifest+": tool "+tool.Path)
		}
	}
	for _, file := range files {
		violations = append(violations, importViolations(t, tree, file, std, local)...)
	}
	return violations
}

func importViolations(t *testing.T, tree fs.FS, file string, std, local map[string]bool) []string {
	t.Helper()
	var violations []string
	src, err := fs.ReadFile(tree, file)
	if err != nil {
		t.Fatal(err)
	}
	set := token.NewFileSet()
	parsed, err := parser.ParseFile(set, file, src, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range parsed.Imports {
		name, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		if std[name] || local[name] {
			continue
		}
		line := set.PositionFor(spec.Pos(), false).Line
		violations = append(violations, fmt.Sprintf("%s:%d: import %q", file, line, name))
	}
	return violations
}

func stdlibViolations(t *testing.T, tree fs.FS, std map[string]bool) []string {
	t.Helper()
	modules := make(map[string][]string)
	var sources, violations []string
	err := fs.WalkDir(tree, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return fs.SkipDir
		}
		if entry.Name() != "go.mod" && !strings.HasSuffix(file, ".go") {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			violations = append(violations, file+": Go source and module files must not be symlinks")
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if entry.Name() == "go.mod" {
			modules[path.Dir(file)] = nil
		} else {
			sources = append(sources, file)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) > 0 {
		return violations
	}
	if _, ok := modules["."]; !ok {
		t.Fatal("missing root go.mod")
	}
	for _, file := range sources {
		dir := path.Dir(file)
		for dir != "." {
			if _, ok := modules[dir]; ok {
				break
			}
			dir = path.Dir(dir)
		}
		modules[dir] = append(modules[dir], file)
	}
	for dir, files := range modules {
		violations = append(violations, moduleViolations(t, tree, dir, files, std)...)
	}
	slices.Sort(violations)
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
		{"allowed", "main.go", "package main\nimport \"net/http\"", ""},
		{"exclude", "go.mod", mod + "exclude example.org/unused v1.0.0\n", ""},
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

func TestStdlibOnlyTrimpath(t *testing.T) {
	if got := dependencyGoBinary(""); got != "go" {
		t.Fatalf("go binary with empty GOROOT = %q, want go from PATH", got)
	}
}

func TestStdlibOnlySymlinks(t *testing.T) {
	for _, file := range []string{"go.mod", "scripts/go.mod", "scripts/main.go"} {
		t.Run(file, func(t *testing.T) {
			tree := fstest.MapFS{"go.mod": {Data: []byte("module sample\n")}}
			tree[file] = &fstest.MapFile{Mode: fs.ModeSymlink, Data: []byte("../outside")}
			want := []string{file + ": Go source and module files must not be symlinks"}
			if got := stdlibViolations(t, tree, nil); !slices.Equal(got, want) {
				t.Fatalf("violations = %q, want %q", got, want)
			}
		})
	}
}

func TestStdlibOnlyModuleBoundaries(t *testing.T) {
	tree := fstest.MapFS{
		"go.mod":             {Data: []byte("module sample\n")},
		"go.work":            {Data: []byte("go 1.21\nuse (\n.\n./scripts\n../shadow\n)\n")},
		"shadow/_ignored.go": {Data: []byte("package shadow")},
		"pkg/pkg.go":         {Data: []byte("package pkg")},
		"main.go":            {Data: []byte("package main\nimport _ \"sample/pkg\"")},
		"scripts/go.mod":     {Data: []byte("module scripts-tool\n")},
		"scripts/main.go":    {Data: []byte("package main\nimport _ \"scripts-tool/pkg\"")},
		"scripts/pkg/pkg.go": {Data: []byte("package pkg")},
	}
	if got := stdlibViolations(t, tree, nil); len(got) != 0 {
		t.Fatalf("local imports rejected: %q", got)
	}
	for _, tc := range []struct{ file, name string }{
		{"scripts/cmd/run.go", "sample/pkg"},
		{"other.go", "sample/scripts/pkg"},
		{"other.go", "sample/shadow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree[tc.file] = &fstest.MapFile{Data: []byte(fmt.Sprintf("package main\nimport _ %q", tc.name))}
			defer delete(tree, tc.file)
			want := []string{fmt.Sprintf("%s:2: import %q", tc.file, tc.name)}
			if got := stdlibViolations(t, tree, nil); !slices.Equal(got, want) {
				t.Fatalf("violations = %q, want %q", got, want)
			}
		})
	}
}
