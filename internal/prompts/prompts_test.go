package prompts

import (
	_ "embed"
	"strings"
	"testing"
)

//go:embed testdata/acp-paths.golden
var inlinePathsPrompt string

//go:embed testdata/acp-list-command.golden
var listCommandPrompt string

func TestACPChangedPathsFallback(t *testing.T) {
	a := ACPReview{Instructions: "rules\n", Repo: "owner/repo", PR: 1, Issue: 2, Branch: "topic", Round: 3, MaxRounds: 4,
		Base: "base", MergeBase: "merge", Head: "head", Changed: "a\nb", Documents: "doc", Criteria: "{{.Head}}"}
	if got := a.Render(); got != inlinePathsPrompt {
		t.Errorf("inline paths: %q", got)
	}
	a.ListCommand = "git list"
	if got := a.Render(); got != listCommandPrompt {
		t.Errorf("fallback: %q", got)
	}
}

func TestFeatureArchiveAssignment(t *testing.T) {
	a := FeatureArchive{Skill: "skill {{.Title}}", Number: 7, Branch: "spec/archive-feature-7", Date: "2026-01-02", Changes: []string{"one", "two"}}
	got := a.Render()
	for _, want := range []string{"skill {{.Title}}\n", "**Feature:** #7\n", "**Archive branch:** spec/archive-feature-7\n", "**Date:** 2026-01-02\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt lacks %q:\n%s", want, got)
		}
	}
	if !strings.HasSuffix(got, "- `openspec/changes/one/`\n- `openspec/changes/two/`\n") {
		t.Fatal(got)
	}
}

func TestArchiveOptionalDescription(t *testing.T) {
	a := Archive{Skill: "skill", Number: 1, Title: "title", Branch: "branch", Date: "2026-01-02", Changes: []string{"one", "two"}}
	got := a.Render()
	if !strings.HasSuffix(got, "- `openspec/changes/one/`\n- `openspec/changes/two/`\n") {
		t.Fatal(got)
	}
	a.Description = "{{.Title}}"
	if withDescription := a.Render(); withDescription != got+"\n**Description:**\n\n{{.Title}}\n" {
		t.Fatal(withDescription)
	}
}

func TestIssueChecksListing(t *testing.T) {
	issue := Issue{Skill: "skill", Number: 3, Title: "title", Body: "body"}
	plain := issue.Render()
	if strings.Contains(plain, "Repository checks") {
		t.Errorf("prompt without checks lists checks:\n%s", plain)
	}
	issue.Checks = []Check{{Name: "test", Run: []string{"npm", "test"}}, {Name: "quoted", Run: []string{"env", `A="<b> & c"`}}}
	got := issue.Render()
	for _, want := range []string{"## Repository checks", "- `test`: `[\"npm\",\"test\"]`\n", "- `quoted`: `[\"env\",\"A=\\\"<b> & c\\\"\"]`\n"} {
		if strings.Count(got, want) != 1 {
			t.Errorf("prompt missing %q once:\n%s", want, got)
		}
	}
	issueText := plain[strings.Index(plain, "## GitHub Issue"):]
	if !strings.HasPrefix(got, "skill\n\n---\n\n## Repository checks") || !strings.HasSuffix(got, "\n---\n\n"+issueText) {
		t.Errorf("checks are not between the skill and the issue:\n%s", got)
	}
	review := Review{Issue: issue, PR: "pr", Branch: "topic", Round: 1, MaxRounds: 2}.Render()
	if strings.Contains(review, "Repository checks") {
		t.Errorf("review prompt lists checks:\n%s", review)
	}
}
