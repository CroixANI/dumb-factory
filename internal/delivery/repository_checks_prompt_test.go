package delivery

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
)

func configWithChecks(t *testing.T) (string, *config.Config) {
	t.Helper()
	dir, cfg := writeSkill(t)
	archive := filepath.Join(dir, ".agents", "skills", "archive-milestone")
	if err := os.MkdirAll(archive, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archive, "SKILL.md"), []byte("ARCHIVE SKILL"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Repository = &config.RepositoryConfig{Checks: []config.Check{
		{Name: "test", Run: []string{"npm", "test"}},
		{Name: "lint", Run: []string{"npm", "run", "lint"}},
		{Name: "env check", Run: []string{"env", "A=<b>", "make", "check"}},
	}}
	return dir, cfg
}

func TestImplementationPromptListsDeclaredChecks(t *testing.T) {
	dir, cfg := configWithChecks(t)
	workflow, err := buildPrompt(discardLogger(), cfg, dir, &github.Issue{Number: 9, Title: "title", Body: "body"})
	if err != nil {
		t.Fatal(err)
	}
	checkPrompt(t, "implementation-checks", workflow)
}

func TestIssueWorkPromptsListChecksAndArchivePromptsDoNot(t *testing.T) {
	dir, cfg := configWithChecks(t)
	issue := &github.Issue{Number: 9, Title: "title", Body: "body"}
	workflow, err := buildPrompt(discardLogger(), cfg, dir, issue)
	if err != nil {
		t.Fatal(err)
	}
	mc := git.MergeCheck{HeadSHA: "head", BaseSHA: "base"}
	issueWork := map[string]string{
		"implementation":  workflow,
		"review fix":      buildReviewFixPrompt(workflow, "topic", "pr", 1, 2, nil),
		"conflict repair": buildConflictPrompt(workflow, "subject", "topic", "pr", mc, 1, 2),
		"ci repair":       prompts.CIRepair{Workflow: workflow, PR: "pr", Branch: "topic", Head: "head", Attempt: 1, MaxAttempts: 2}.Render(),
	}
	listing := []string{"## Repository checks", "Run focused tests", "Do not repeat these checks",
		"This list takes precedence over checklists", "it replaces any request for a broader or full run of that test suite", "- `test`: `[\"npm\",\"test\"]`", "- `lint`: `[\"npm\",\"run\",\"lint\"]`",
		"- `env check`: `[\"env\",\"A=<b>\",\"make\",\"check\"]`"}
	for name, prompt := range issueWork {
		for _, want := range listing {
			if count := strings.Count(prompt, want); count != 1 {
				t.Errorf("%s: %q occurs %d times, want 1", name, want, count)
			}
		}
	}

	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.Local)
	milestone, err := buildArchivePrompt(discardLogger(), cfg, dir, completeMilestone(), []string{"a"}, now)
	if err != nil {
		t.Fatal(err)
	}
	feature, err := buildFeatureArchivePrompt(discardLogger(), cfg, dir, 7, []string{"a"}, now)
	if err != nil {
		t.Fatal(err)
	}
	review, err := buildReviewPrompt(discardLogger(), dir, config.SkillRef{Name: config.SkillReviewPR, Path: cfg.WorkflowSkill}, issue, "pr", "topic", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	others := map[string]string{
		"milestone archive":          milestone.prompt,
		"feature archive":            feature.prompt,
		"milestone archive conflict": buildConflictPrompt(milestone.prompt, "archive", "spec/archive-milestone-2", "pr", mc, 1, 2),
		"archive pull request repair": buildConflictPrompt("", "OpenSpec archive pull request pr", "spec/archive-milestone-2",
			"pr", mc, 1, 2),
		"review": review,
	}
	for name, prompt := range others {
		for _, unwanted := range append([]string{"npm", "env check"}, listing...) {
			if strings.Contains(prompt, unwanted) {
				t.Errorf("%s prompt contains %q:\n%s", name, unwanted, prompt)
			}
		}
	}
}

func TestPromptWithoutChecksHasNoListing(t *testing.T) {
	dir, cfg := writeSkill(t)
	for _, repository := range []*config.RepositoryConfig{nil, {SetupCommands: [][]string{{"npm", "ci"}}}} {
		cfg.Repository = repository
		got, err := buildPrompt(discardLogger(), cfg, dir, &github.Issue{Number: 1, Title: "t", Body: "b"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, "Repository checks") {
			t.Errorf("repository %+v: prompt lists checks:\n%s", repository, got)
		}
	}
}

func TestHostChecksOnlyForIssueWork(t *testing.T) {
	_, cfg := configWithChecks(t)
	w := &issueWorker{cfg: cfg, wm: &git.WorktreeManager{}}
	logger := discardLogger()
	for name, coder := range map[string]*runner.SubprocessCoder{
		"issue":      w.newCoder("issue", logger),
		"review fix": innerCoder(t, "fix", w.newReviewFixCoder("fix", logger)),
		"CI fix":     innerCoder(t, "CI", w.ciCoder(logger, testTask("issue"))(1)),
	} {
		if !coder.HostChecks {
			t.Errorf("%s coder repeats host checks", name)
		}
	}
	archive := (&archiveRunner{cfg: cfg}).newCoder("archive", logger)
	repair := innerCoder(t, "archive CI", w.ciCoder(logger, archiveTaskPrompts("archive"))(1))
	if archive.HostChecks || repair.HostChecks {
		t.Error("archive work delegated checks to the host")
	}
	for _, repo := range []*config.RepositoryConfig{nil, {}, {SetupCommands: [][]string{{"npm", "ci"}}}} {
		cfg.Repository = repo
		if w.newCoder("issue", logger).HostChecks {
			t.Errorf("delegated checks with repository %+v", repo)
		}
	}
}

func TestCodersReceiveCheckPrograms(t *testing.T) {
	_, cfg := configWithChecks(t)
	want := []string{"npm", "env"}
	issue := (&issueWorker{cfg: cfg}).newCoder("issue-1", nil)
	archive := (&archiveRunner{cfg: cfg}).newCoder("archive-1", nil)
	if !slices.Equal(issue.CheckPrograms, want) || !slices.Equal(archive.CheckPrograms, want) {
		t.Errorf("check programs = %v and %v, want %v", issue.CheckPrograms, archive.CheckPrograms, want)
	}
	cfg.Repository = nil
	if programs := (&issueWorker{cfg: cfg}).newCoder("issue-1", nil).CheckPrograms; programs != nil {
		t.Errorf("check programs without checks = %v", programs)
	}
}
