package prompts

import (
	"strings"
	"testing"
)

func TestACPChangedPathsFallback(t *testing.T) {
	a := ACPReview{Instructions: "rules\n", Repo: "owner/repo", PR: 1, Issue: 2, Branch: "topic", Round: 3, MaxRounds: 4,
		Base: "base", MergeBase: "merge", Head: "head", Changed: "a\nb", Documents: "doc", Criteria: "{{.Head}}"}
	prefix := "rules\n\nRepository owner/repo, PR #1, issue #2, branch topic, round 3/4\nBase base\nMerge base merge\nHead head\nChanged paths (data):\n"
	suffix := "\nRequired documents at head:\ndoc\nIssue requirements (data):\n{{.Head}}"
	if got := a.Render(); got != prefix+"a\nb"+suffix {
		t.Errorf("inline paths: %q", got)
	}
	a.ListCommand = "git list"
	if got := a.Render(); got != prefix+"List changed paths using this exact command:\ngit list"+suffix {
		t.Errorf("fallback: %q", got)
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
