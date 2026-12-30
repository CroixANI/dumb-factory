package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

var RunSetupWithInput = runSetup

func checkSetupFailure(t *testing.T, input io.Reader) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := runSetup(path, input)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat after rejected input = %v, want no config file", err)
	}
	if cfg != nil || err == nil {
		t.Fatalf("runSetup returned (%+v, %v), want nil config and an error", cfg, err)
	}
	return err
}

func TestRunSetupInterruptedInput(t *testing.T) {
	checkReadError := func(input io.Reader, cause error) {
		t.Helper()
		if err := checkSetupFailure(t, input); !errors.Is(err, cause) {
			t.Errorf("runSetup error = %v, want %v", err, cause)
		}
	}
	answers := []string{"owner/repo", "claude", "skill.md", "", "", "2"}
	var input string
	for _, answer := range answers {
		checkReadError(strings.NewReader(input), io.EOF)
		input += answer + "\n"
	}
	partial := strings.TrimSuffix(input, "\n")
	checkReadError(strings.NewReader(partial), io.EOF)
	failure := errors.New("input failed")
	checkReadError(io.MultiReader(strings.NewReader(partial), iotest.ErrReader(failure)), failure)
}

func TestRunSetupInvalidRequiredAnswers(t *testing.T) {
	for _, tc := range []struct {
		field string
		input string
		want  string
	}{
		{"coder", "owner/repo\n \t\nskill.md\n\n\n\n", "coder binary is required"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			err := checkSetupFailure(t, strings.NewReader(tc.input))
			if err.Error() != tc.want {
				t.Errorf("runSetup error = %q, want %q", err, tc.want)
			}
		})
	}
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
			name:  "omitted skill",
			input: "o/r\nclaude\n \t\n\n\n\n",
			want: Config{
				Repo: "o/r", Coder: AgentConfig{Provider: ProviderClaude, Binary: "claude"},
				PollInterval: DefaultPollInterval, Slots: DefaultSlots, LogDir: DefaultLogDir,
			},
		},
		{
			name:  "explicit default skill",
			input: "o/r\nclaude\n.agents/skills/implement-issue/SKILL.md\n\n\n\n",
			want: Config{
				Repo: "o/r", Coder: AgentConfig{Provider: ProviderClaude, Binary: "claude"},
				WorkflowSkill: DefaultWorkflowSkill, PollInterval: DefaultPollInterval,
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
			if err != nil || got == nil || !reflect.DeepEqual(*got, tc.want) {
				t.Fatalf("runSetup = (%+v, %v), want %+v", got, err, tc.want)
			}
			saved, err := Load(path)
			if err != nil || saved == nil || !reflect.DeepEqual(*saved, tc.want) {
				t.Fatalf("Load = (%+v, %v), want %+v", saved, err, tc.want)
			}
			raw := readConfigText(t, path)
			if got, want := strings.Contains(raw, `"workflow_skill"`), tc.want.WorkflowSkill != ""; got != want {
				t.Errorf("saved config has workflow_skill = %v, want %v:\n%s", got, want, raw)
			}
			implement, _ := saved.Worker(RoleImplement)
			if implement.Skill.Path != tc.want.WorkflowSkill {
				t.Errorf("implement skill path = %q, want %q", implement.Skill.Path, tc.want.WorkflowSkill)
			}
		})
	}
}
