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
