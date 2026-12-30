package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/config"
)

func flagValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	i := slices.Index(args, flag)
	if i == -1 || i+1 == len(args) || slices.Index(args[i+1:], flag) != -1 {
		t.Fatalf("want exactly one %s flag in %v", flag, args)
	}
	return args[i+1]
}

func TestClaudeAllowedToolsFollowDeclaredChecks(t *testing.T) {
	hostCommit := func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
		return "", nil, nil
	}
	goTools := []string{"Bash(go *)", "Bash(gofmt *)", "Bash(golangci-lint *)"}
	for _, tc := range []struct {
		name            string
		coder           SubprocessCoder
		builtIn, denied string
		wantRule        []string
	}{
		{"default npm", SubprocessCoder{CheckPrograms: []string{"npm"}}, DefaultAllowedTools, deniedSchedulingTools, []string{"Bash(npm *)"}},
		{"edit only npm", SubprocessCoder{EditOnly: true, CheckPrograms: []string{"npm"}}, editTools, deniedEditTools, []string{"Bash(npm *)"}},
		{"host commit npm", SubprocessCoder{BeginEdits: hostCommit, CheckPrograms: []string{"npm"}}, editTools, deniedEditTools, []string{"Bash(npm *)"}},
		{"default launchers", SubprocessCoder{CheckPrograms: []string{"env", "make"}}, DefaultAllowedTools, deniedSchedulingTools, []string{"Bash(env *)", "Bash(make *)"}},
		{"edit only launchers", SubprocessCoder{EditOnly: true, CheckPrograms: []string{"env", "./tools/make.exe"}}, editTools, deniedEditTools, []string{"Bash(env *)", "Bash(./tools/make.exe *)"}},
		{"default without checks", SubprocessCoder{}, DefaultAllowedTools, deniedSchedulingTools, nil},
		{"edit only without checks", SubprocessCoder{EditOnly: true}, editTools, deniedEditTools, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.coder.buildArgs()
			allowed := strings.Split(flagValue(t, args, "--allowedTools"), ",")
			want := append(strings.Split(tc.builtIn, ","), tc.wantRule...)
			if !slices.Equal(allowed, want) {
				t.Errorf("allowed tools = %v, want %v", allowed, want)
			}
			for _, tool := range goTools {
				if slices.Contains(allowed, tool) {
					t.Errorf("allowed tools contain %s: %v", tool, allowed)
				}
			}
			if denied := flagValue(t, args, "--disallowedTools"); denied != tc.denied {
				t.Errorf("denied tools = %q, want %q", denied, tc.denied)
			}
		})
	}
}

func TestBuiltInClaudeToolsHaveNoBuildCommands(t *testing.T) {
	for name, tools := range map[string]string{"default": DefaultAllowedTools, "edit only": editTools} {
		for _, tool := range strings.Split(tools, ",") {
			if !strings.HasPrefix(tool, "Bash(") {
				continue
			}
			if !strings.HasPrefix(tool, "Bash(git ") && tool != "Bash(gh *)" {
				t.Errorf("%s built-in list allows %s", name, tool)
			}
		}
	}
	for _, tool := range strings.Split(editTools, ",") {
		if tool == "Bash(gh *)" || tool == "Bash(git *)" {
			t.Errorf("edit-only built-in list allows %s", tool)
		}
	}
}

func TestCustomAllowedToolsIgnoreCheckPrograms(t *testing.T) {
	coder := SubprocessCoder{AllowedTools: "Read,Edit", CheckPrograms: []string{"npm"}}
	if allowed := flagValue(t, coder.buildArgs(), "--allowedTools"); allowed != "Read,Edit" {
		t.Errorf("allowed tools = %q, want the custom list", allowed)
	}
}

func TestNewSubprocessCoderPassesCheckPrograms(t *testing.T) {
	repository := &config.RepositoryConfig{Checks: []config.Check{
		{Name: "test", Run: []string{"npm", "test"}},
		{Name: "lint", Run: []string{"npm", "run", "lint"}},
	}}
	coder := NewSubprocessCoder(config.AgentConfig{}, SubprocessOptions{CheckPrograms: repository.CheckPrograms()})
	coder.EditOnly = true
	if allowed := flagValue(t, coder.buildArgs(), "--allowedTools"); allowed != editTools+",Bash(npm *)" {
		t.Errorf("allowed tools = %q", allowed)
	}
}

func TestClaudeCoderRunReceivesCheckRule(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "peer", "claude-stream",
		`{"type":"result","structured_output":{"status":"failed","prUrl":null,"branch":null,"summary":"stop"}}`+"\n")
	coder := SubprocessCoder{Binary: bin, EditOnly: true, CheckPrograms: []string{"npm"}}
	if _, err := coder.Run(context.Background(), "implement", dir); err != nil {
		t.Fatalf("run: %v", err)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), editTools+",Bash(npm *)") || !strings.Contains(string(args), deniedEditTools) {
		t.Errorf("args = %s", args)
	}
}
