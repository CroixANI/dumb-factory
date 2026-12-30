package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func loadJSON(t *testing.T, body string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func loadRepository(t *testing.T, block string) (*RepositoryConfig, error) {
	t.Helper()
	cfg, err := loadJSON(t, `{"repo":"o/r","coder":"claude","repository":`+block+`}`)
	if err != nil {
		return nil, err
	}
	return cfg.Repository, nil
}

func TestRepositoryBlockLoadSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	body := `{"repo":"o/r","coder":"claude","repository":{
		"setup_commands":[["npm","ci"],["git","submodule","update"],["C:\\Program Files\\nodejs\\npm.cmd","run",""]],
		"checks":[{"name":"test","run":["npm","test"]},{"name":"lint","run":["npm","run","lint"]}]}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := &RepositoryConfig{
		SetupCommands: [][]string{{"npm", "ci"}, {"git", "submodule", "update"}, {`C:\Program Files\nodejs\npm.cmd`, "run", ""}},
		Checks:        []Check{{Name: "test", Run: []string{"npm", "test"}}, {Name: "lint", Run: []string{"npm", "run", "lint"}}},
	}
	if !reflect.DeepEqual(cfg.Repository, want) {
		t.Fatalf("repository = %+v, want %+v", cfg.Repository, want)
	}
	if !cfg.Repository.DeclaresCommands() || cfg.Repository.EffectiveCheckTimeout() != 600*time.Second {
		t.Errorf("declares = %t, timeout = %s", cfg.Repository.DeclaresCommands(), cfg.Repository.EffectiveCheckTimeout())
	}

	cfg.Repository.CheckTimeout = 900
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved, cfg) || saved.Repository.EffectiveCheckTimeout() != 900*time.Second {
		t.Errorf("saved = %+v, want %+v", saved.Repository, cfg.Repository)
	}
}

func TestRepositoryBlockAbsent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"repo":"o/r","coder":"claude"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repository != nil || cfg.Repository.DeclaresCommands() || cfg.Repository.EffectiveCheckTimeout() != DefaultCheckTimeout {
		t.Fatalf("repository = %+v", cfg.Repository)
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "repository") {
		t.Fatalf("saved config = %s, %v", data, err)
	}
}

func TestRepositoryBlockWithoutCommands(t *testing.T) {
	for _, block := range []string{`null`, `{}`, `{"setup_commands":[],"checks":[]}`, `{"setup_commands":null,"checks":null}`, `{"check_timeout":30}`} {
		t.Run(block, func(t *testing.T) {
			repo, err := loadRepository(t, block)
			if err != nil || repo.DeclaresCommands() {
				t.Fatalf("repository = %+v, %v", repo, err)
			}
		})
	}
	for _, block := range []string{`{"setup_commands":[["npm","ci"]]}`, `{"checks":[{"name":"test","run":["npm","test"]}]}`} {
		repo, err := loadRepository(t, block)
		if err != nil || !repo.DeclaresCommands() {
			t.Errorf("%s: repository = %+v, %v", block, repo, err)
		}
	}
}

func TestRepositoryCheckTimeout(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", DefaultCheckTimeout},
		{`"check_timeout":null`, DefaultCheckTimeout},
		{`"check_timeout":0`, DefaultCheckTimeout},
		{`"check_timeout":-0`, DefaultCheckTimeout},
		{`"check_timeout":1`, time.Second},
		{`"check_timeout":600`, 600 * time.Second},
		{`"check_timeout":86400`, 86400 * time.Second},
	} {
		t.Run(tc.value, func(t *testing.T) {
			repo, err := loadRepository(t, `{`+tc.value+`}`)
			if err != nil || repo.EffectiveCheckTimeout() != tc.want {
				t.Fatalf("timeout = %v, %v, want %s", repo, err, tc.want)
			}
		})
	}
	for _, value := range []string{"-1", "86401", "1.5", "600.0", "1e3", `"600"`, "true", "[600]", "99999999999999999999"} {
		t.Run(value, func(t *testing.T) {
			repo, err := loadRepository(t, `{"check_timeout":`+value+`}`)
			if err == nil || !strings.Contains(err.Error(), "repository.check_timeout") {
				t.Fatalf("timeout %s = %+v, %v, want an error naming the field", value, repo, err)
			}
		})
	}
}

func TestRepositoryBlockInvalid(t *testing.T) {
	for _, tc := range []struct {
		name, block, field string
	}{
		{"block is an array", `[]`, "repository"},
		{"setup commands are a string", `{"setup_commands":"npm ci"}`, "setup_commands"},
		{"setup command is a string", `{"setup_commands":["npm ci"]}`, "setup_commands"},
		{"setup argument is a number", `{"setup_commands":[["npm",1]]}`, "setup_commands"},
		{"empty setup command", `{"setup_commands":[["npm","ci"],[]]}`, "repository.setup_commands[1] must be a non-empty argument array"},
		{"null setup command", `{"setup_commands":[null]}`, "repository.setup_commands[0] must be a non-empty argument array"},
		{"empty setup program", `{"setup_commands":[["","ci"]]}`, "repository.setup_commands[0][0] must name a program"},
		{"blank setup program", `{"setup_commands":[[" \t"]]}`, "repository.setup_commands[0][0] must name a program"},
		{"checks are an object", `{"checks":{"name":"test","run":["npm","test"]}}`, "checks"},
		{"check is a string", `{"checks":["npm test"]}`, "checks"},
		{"run is a string", `{"checks":[{"name":"test","run":"npm test"}]}`, "run"},
		{"name is a number", `{"checks":[{"name":1,"run":["npm","test"]}]}`, "name"},
		{"missing name", `{"checks":[{"run":["npm","test"]}]}`, "repository.checks[0].name must not be empty"},
		{"empty name", `{"checks":[{"name":"","run":["npm","test"]}]}`, "repository.checks[0].name must not be empty"},
		{"blank name", `{"checks":[{"name":"  ","run":["npm","test"]}]}`, "repository.checks[0].name must not be empty"},
		{"duplicate names", `{"checks":[{"name":"test","run":["npm","test"]},{"name":"lint","run":["npm","run","lint"]},{"name":"test","run":["make","test"]}]}`,
			`repository.checks[2].name "test" duplicates repository.checks[0].name`},
		{"missing run", `{"checks":[{"name":"test"}]}`, "repository.checks[0].run must be a non-empty argument array"},
		{"empty run", `{"checks":[{"name":"test","run":[]}]}`, "repository.checks[0].run must be a non-empty argument array"},
		{"empty check program", `{"checks":[{"name":"test","run":["","test"]}]}`, "repository.checks[0].run[0] must name a program"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, err := loadRepository(t, tc.block)
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("load = %+v, %v, want an error naming %q", repo, err, tc.field)
			}
		})
	}
}

func TestRepositoryCheckPrograms(t *testing.T) {
	for _, program := range []string{
		"npm", "make", "env", "npx", "sh", "go", "/usr/bin/npm", `C:\tools\npm.exe`, "./scripts/check",
		"legit", "gitk", "ghost", "gh-dash", "git-lfs", "git.cmd", "gh.exe.bak", "/opt/git/bin/npm", `C:\gh\make.exe`, "naïve",
	} {
		t.Run("accepts "+program, func(t *testing.T) {
			if err := validateCheckProgram("run[0]", program); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, program := range []string{
		"git", "gh", "GIT", "Gh", "git.exe", "Git.exe", "GH.EXE", "gh.Exe",
		"/usr/bin/git", "/usr/local/bin/GH", `C:\tools\GH.EXE`, `C:\Program-Files\Git\bin\git.exe`, "C:/tools/gh.exe",
		`tools\git`, "tools/gh", `mixed/dir\Git.EXE`, `\\server\share\gh.exe`,
	} {
		t.Run("refuses "+program, func(t *testing.T) {
			err := validateCheckProgram("run[0]", program)
			if err == nil || !strings.Contains(err.Error(), "cannot run git or gh") {
				t.Fatalf("validate %q = %v", program, err)
			}
		})
	}
	for _, r := range []rune{' ', '\t', '\n', '\r', '\v', '\f', '\u00a0', '\u2003', '\x00', '\x1b', '\x7f', '\u0085', ',', '(', ')', '*'} {
		program := "np" + string(r) + "m"
		t.Run("refuses "+program, func(t *testing.T) {
			err := validateCheckProgram("run[0]", program)
			if err == nil || !strings.Contains(err.Error(), "cannot form one exact permission rule") {
				t.Fatalf("validate %q = %v", program, err)
			}
		})
	}
}

func TestRepositoryCheckProgramsRefusedAtLoad(t *testing.T) {
	for _, program := range []string{"git", `C:\\tools\\GH.EXE`, "npm test", "npm,x", "make*"} {
		t.Run(program, func(t *testing.T) {
			_, err := loadRepository(t, `{"checks":[{"name":"ok","run":["npm","test"]},{"name":"bad","run":["`+program+`","status"]}]}`)
			if err == nil || !strings.Contains(err.Error(), "repository.checks[1].run[0]") {
				t.Fatalf("load = %v, want an error naming repository.checks[1].run[0]", err)
			}
		})
	}
	repo, err := loadRepository(t, `{"setup_commands":[["git","submodule","update"],["C:\\tools\\gh.exe","auth","status"]]}`)
	if err != nil || len(repo.SetupCommands) != 2 {
		t.Fatalf("setup commands with git and gh = %+v, %v", repo, err)
	}
}

func TestCheckCommandSource(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	nested := filepath.Join(main, "nested")
	task := filepath.Join(root, "tasks", "issue-1")
	sibling := filepath.Join(root, "tasks", "issue-10")
	for _, dir := range []string{filepath.Join(nested, "sub"), task, sibling, filepath.Join(main, "sub")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string) string {
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	linked := []string{nested, task, filepath.Join(root, "missing")}
	accepted := []string{
		write(filepath.Join(main, "config.json")),
		write(filepath.Join(main, "sub", "config.json")),
		write(filepath.Join(sibling, "config.json")),
		write(filepath.Join(root, "config.json")),
	}
	refused := []string{
		write(filepath.Join(nested, "config.json")),
		write(filepath.Join(nested, "sub", "config.json")),
		write(filepath.Join(task, "config.json")),
		filepath.Join(main, "..", "tasks", "issue-1", "config.json"),
	}
	links := map[string]string{
		filepath.Join(root, "file-link.json"):     filepath.Join(task, "config.json"),
		filepath.Join(main, "nested-link.json"):   filepath.Join(nested, "config.json"),
		filepath.Join(root, "dir-link"):           task,
		filepath.Join(main, "accepted-link.json"): filepath.Join(main, "config.json"),
	}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Logf("symbolic links unavailable: %v", err)
			links = nil
			break
		}
	}
	if links != nil {
		refused = append(refused, filepath.Join(root, "file-link.json"), filepath.Join(main, "nested-link.json"), filepath.Join(root, "dir-link", "config.json"))
		accepted = append(accepted, filepath.Join(main, "accepted-link.json"))
	}

	for _, path := range accepted {
		if err := CheckCommandSource(path, linked); err != nil {
			t.Errorf("CheckCommandSource(%s) = %v, want accepted", path, err)
		}
	}
	for _, path := range refused {
		err := CheckCommandSource(path, linked)
		if !errors.Is(err, ErrCommandSourceInLinkedWorktree) || !strings.Contains(err.Error(), path) {
			t.Errorf("CheckCommandSource(%s) = %v, want a refusal naming the path", path, err)
		}
	}
	if err := CheckCommandSource(filepath.Join(task, "config.json"), nil); err != nil {
		t.Errorf("CheckCommandSource without linked worktrees = %v", err)
	}
	if err := CheckCommandSource(filepath.Join(root, "absent.json"), linked); err == nil || errors.Is(err, ErrCommandSourceInLinkedWorktree) {
		t.Errorf("CheckCommandSource for a missing file = %v, want a resolution error", err)
	}
}

func TestCheckPrograms(t *testing.T) {
	repo, err := loadRepository(t, `{"setup_commands":[["pnpm","install"]],"checks":[
		{"name":"test","run":["npm","test"]},
		{"name":"env","run":["env","A=1","make"]},
		{"name":"lint","run":["npm","run","lint"]},
		{"name":"tool","run":["./bin/check.exe"]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := repo.CheckPrograms(), []string{"npm", "env", "./bin/check.exe"}; !reflect.DeepEqual(got, want) {
		t.Errorf("check programs = %v, want %v", got, want)
	}
	if got := len(repo.DeclaredChecks()); got != 4 {
		t.Errorf("declared checks = %d, want 4", got)
	}
	for _, empty := range []*RepositoryConfig{nil, {}, {SetupCommands: [][]string{{"npm", "ci"}}}} {
		if empty.CheckPrograms() != nil || empty.DeclaredChecks() != nil {
			t.Errorf("repository %+v: programs = %v, checks = %v", empty, empty.CheckPrograms(), empty.DeclaredChecks())
		}
	}
}
