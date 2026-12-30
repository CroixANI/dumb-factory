package delivery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
)

func writeSkill(t *testing.T) (string, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("SKILL"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, &config.Config{WorkflowSkill: "SKILL.md"}
}

func TestBuildPromptWithMilestone(t *testing.T) {
	dir, cfg := writeSkill(t)
	issue := &github.Issue{
		Number:    14,
		Title:     "Wire pool",
		Body:      "do it",
		Milestone: &github.Milestone{Title: "release/0.0.2"},
	}
	got, err := buildPrompt(discardLogger(), cfg, dir, issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SKILL", "## GitHub Issue #14", "**Title:** Wire pool", "**Milestone:** release/0.0.2", "**Body:**\n\ndo it"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "**Milestone:**") > strings.Index(got, "**Body:**") {
		t.Errorf("milestone should precede body:\n%s", got)
	}
}

func TestBuildPromptWithoutMilestone(t *testing.T) {
	dir, cfg := writeSkill(t)
	for name, ms := range map[string]*github.Milestone{"nil": nil, "empty": {Title: "  "}} {
		t.Run(name, func(t *testing.T) {
			got, err := buildPrompt(discardLogger(), cfg, dir, &github.Issue{Number: 1, Title: "t", Body: "b", Milestone: ms})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got, "Milestone") {
				t.Errorf("prompt should omit milestone:\n%s", got)
			}
		})
	}
}

func TestBuildPromptMissingSkill(t *testing.T) {
	_, err := buildPrompt(discardLogger(), &config.Config{WorkflowSkill: "nope.md"}, t.TempDir(), &github.Issue{Number: 1})
	if err == nil {
		t.Fatal("expected error for missing skill file")
	}
}
