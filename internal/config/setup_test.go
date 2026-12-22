package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func checkSetupFailure(t *testing.T, input io.Reader, cause error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := runSetup(path, input)
	if cfg != nil || err == nil {
		t.Errorf("runSetup returned (%+v, %v), want nil config and an error", cfg, err)
	}
	if cause != nil && !errors.Is(err, cause) {
		t.Errorf("runSetup error = %v, want %v", err, cause)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat after rejected input = %v, want no config file", err)
	}
}

func TestRunSetupInterruptedInput(t *testing.T) {
	answers := []string{"owner/repo", "claude", "skill.md", "", "", "2"}
	var input string
	for _, answer := range answers {
		checkSetupFailure(t, strings.NewReader(input), io.EOF)
		input += answer + "\n"
	}
	partial := strings.TrimSuffix(input, "\n")
	checkSetupFailure(t, strings.NewReader(partial), io.EOF)
	failure := errors.New("input failed")
	checkSetupFailure(t, io.MultiReader(strings.NewReader(partial), iotest.ErrReader(failure)), failure)
}

func TestRunSetupInvalidRequiredAnswers(t *testing.T) {
	for _, repo := range []string{
		"", " \t", "repo", "/repo", "owner/", "owner/repo/extra", "owner /repo", "owner/ repo",
		"../repo", "owner/..", "owner/repo?", "https://github.com/owner/repo",
		"-owner/repo", "owner-/repo", "owner/.hidden", "owner/repo.",
		strings.Repeat("a", 40) + "/repo", "owner/" + strings.Repeat("r", 101),
	} {
		t.Run(repo, func(t *testing.T) {
			checkSetupFailure(t, strings.NewReader(repo+"\nclaude\nskill.md\n\n\n\n"), nil)
		})
	}
	checkSetupFailure(t, strings.NewReader("owner/repo\n \t\nskill.md\n\n\n\n"), nil)
	checkSetupFailure(t, strings.NewReader("owner/repo\nclaude\n \t\n\n\n\n"), nil)
}

func TestRunSetupCompleteInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  Config
	}{
		{
			name:  "defaults",
			input: " o/r \r\n claude \r\n skill.md \r\n\r\n \r\n\r\n",
			want: Config{
				Repo: "o/r", Coder: AgentConfig{Provider: ProviderClaude, Binary: "claude"},
				WorkflowSkill: "skill.md", PollInterval: DefaultPollInterval,
				Slots: DefaultSlots, LogDir: DefaultLogDir,
			},
		},
		{
			name:  "explicit",
			input: "My_Org/Repo-1.go\ncustom\npath to/skill.md\n agent:ready \n45\n3\n",
			want: Config{
				Repo: "My_Org/Repo-1.go", Coder: AgentConfig{Binary: "custom"},
				WorkflowSkill: "path to/skill.md", IssueLabel: "agent:ready",
				PollInterval: 45, Slots: 3, LogDir: DefaultLogDir,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			got, err := runSetup(path, strings.NewReader(tc.input))
			if err != nil || got == nil || *got != tc.want {
				t.Fatalf("runSetup = (%+v, %v), want %+v", got, err, tc.want)
			}
			saved, err := Load(path)
			if err != nil || saved == nil || *saved != tc.want {
				t.Fatalf("Load = (%+v, %v), want %+v", saved, err, tc.want)
			}
		})
	}
}
