package delivery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
)

func checkPrompt(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "prompts", name+".golden")
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s prompt changed\ngot %q\nwant %q", name, got, want)
	}
}

func TestPromptBytes(t *testing.T) {
	dir, cfg := writeSkill(t)
	if err := os.WriteFile(filepath.Join(dir, cfg.WorkflowSkill), []byte("skill {{.Title}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	issue := &github.Issue{Number: 9, Title: "title", Body: "{{end}}\nbody", Milestone: &github.Milestone{Title: " release "}}
	workflow, err := buildPrompt(discardLogger(), cfg, dir, issue)
	if err != nil {
		t.Fatal(err)
	}
	checkPrompt(t, "implementation", workflow)
	checkPrompt(t, "resume-implementation", prompts.ResumeImplementation())
	snapshot := prompts.ImplementationRetry{
		Branch: "spec/archive-milestone-2", StartSHA: "head", HeadSHA: "head", AheadOf: "starting commit",
		Paths: []prompts.ImplementationPath{{Status: "??", Name: "path with spaces.md"}}, Overflow: true, ProtectedOmitted: true,
	}
	checkPrompt(t, "resume-archive", prompts.ResumeArchive(snapshot))
	issue.Milestone = nil
	review, err := buildReviewPrompt(discardLogger(), dir, config.SkillRef{Name: config.SkillReviewPR, Path: cfg.WorkflowSkill}, issue, "pr", "topic", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	checkPrompt(t, "review", review)
	result := &runner.ReviewResult{Summary: " summary ", Comments: []runner.ReviewComment{
		{File: " a.go ", Line: 4, Severity: " major ", Comment: " {{.Branch}} "}, {Comment: "note"},
	}}
	checkPrompt(t, "review-fix", buildReviewFixPrompt("work", "topic", "pr", 1, 2, result))
	checkPrompt(t, "review-empty", buildReviewFixPrompt("work", "topic", "pr", 2, 3, nil))
	snapshot.Branch, snapshot.AheadOf = "topic", "published PR head"
	snapshot.Overflow, snapshot.ProtectedOmitted = false, false
	checkPrompt(t, "resume-review", prompts.ResumeReviewWithSnapshot("head", &snapshot))
	checkPrompt(t, "resume-review-fallback", reviewFixResume("head"))
	checkPrompt(t, "resume-ci", prompts.ResumeCIRepair(snapshot))
	mc := git.MergeCheck{HeadSHA: "head", BaseSHA: "base"}
	checkPrompt(t, "conflict", buildConflictPrompt("work", " subject ", "topic", "pr", mc, 1, 3))
	checkPrompt(t, "conflict-bare", buildConflictPrompt(" ", "", "topic", "", mc, 2, 3))
	checkPrompt(t, "resume-conflict", conflictResumeNote(mc))
}

func TestProviderPromptBytes(t *testing.T) {
	checkPrompt(t, "acp-instructions", acpInstructions)
	checkPrompt(t, "host-commit", prompts.HostCommit("topic", "{{.Branch}}", false))
	checkPrompt(t, "agy", prompts.AGYStart("skill {{.Title}}\n")+"patch"+prompts.AGYEnd())
	ci := prompts.CIRepair{
		Workflow: "workflow", PR: "pr", Branch: "topic", Head: "head",
		Attempt: 2, MaxAttempts: maxCIAttempts, RunID: 45, Evidence: "log \"{{.Head}}\"\nline",
	}
	checkPrompt(t, "ci", ci.Render())
}

func TestCoderPromptsIncludeFullSuiteInstructionsOnce(t *testing.T) {
	dir, cfg := writeSkill(t)
	if err := os.WriteFile(filepath.Join(dir, cfg.WorkflowSkill), []byte("skill\n"), 0600); err != nil {
		t.Fatal(err)
	}
	implementation, err := buildPrompt(discardLogger(), cfg, dir, &github.Issue{Number: 9, Title: "title"})
	if err != nil {
		t.Fatal(err)
	}
	assignments := map[string]string{
		"implementation":  implementation,
		"review fix":      buildReviewFixPrompt("work", "topic", "pr", 1, 2, nil),
		"conflict repair": buildConflictPrompt("work", "subject", "topic", "pr", git.MergeCheck{HeadSHA: "head", BaseSHA: "base"}, 1, 2),
		"archive":         (prompts.Archive{Skill: "skill", Number: 1, Branch: "topic"}).Render(),
	}
	for name, assignment := range assignments {
		t.Run(name, func(t *testing.T) {
			got := prompts.HostCommit("topic", assignment, false)
			for _, instruction := range []string{
				"Run targeted tests while working.",
				"run the full required test suite once",
				"with detailed output showing failures and sandbox-only skips",
				"If the tool does not save long output itself and a temporary file outside the worktree is permitted, send output there during this run. If output is truncated, read the saved file.",
				"Never write test output into the worktree",
				"Read both from that output",
				"do not repeat the suite only to list skips",
				"After any edit, run all required checks again on the final state.",
				"Fix failures caused by your changes.",
				"Report any sandbox-only test skips. CI must still exercise the full suite.",
			} {
				if count := strings.Count(got, instruction); count != 1 {
					t.Errorf("instruction %q occurs %d times, want 1", instruction, count)
				}
			}
		})
	}
}
