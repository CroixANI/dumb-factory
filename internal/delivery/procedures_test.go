package delivery

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/skills"
)

func procedureConfig() *config.Config {
	return &config.Config{
		Repo:                "o/r",
		Coder:               config.AgentConfig{Provider: config.ProviderClaude},
		Reviewer:            &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: config.ProviderAntigravity}},
		AutoArchiveOpenSpec: true,
		AutoCloseMilestone:  true,
		Repository: &config.RepositoryConfig{Checks: []config.Check{
			{Name: "test", Run: []string{"npm", "test"}},
		}},
	}
}

func embeddedProcedure(t *testing.T, name skills.Name) string {
	t.Helper()
	skill, err := skills.Resolve(discardLogger(), t.TempDir(), name, "")
	if err != nil || skill.Origin != skills.Embedded {
		t.Fatalf("embedded %s: %+v, %v", name, skill, err)
	}
	return skill.Content
}

func repositoryEntries(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	if err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		entries = append(entries, path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestWorkerBindingsNameBundledProcedures(t *testing.T) {
	cfg := procedureConfig()
	workers := cfg.Workers()
	if len(workers) != 5 {
		t.Fatalf("Workers() = %+v, want every role", workers)
	}
	for _, worker := range workers {
		got, err := resolveProcedure(discardLogger(), cfg, t.TempDir(), worker.Role)
		if err != nil || got != embeddedProcedure(t, skills.Name(worker.Skill.Name)) {
			t.Errorf("role %s: procedure %q, %v", worker.Role, got, err)
		}
	}
}

func TestPromptsUseBundledProcedureOfEachRole(t *testing.T) {
	root := t.TempDir()
	before := repositoryEntries(t, root)
	cfg := procedureConfig()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	issue := &github.Issue{Number: 9, Title: "title", Body: "body"}

	task, err := buildTaskPrompts(logger, cfg, root, issue)
	if err != nil {
		t.Fatal(err)
	}
	review, err := buildReviewPrompt(logger, root, cfg.Reviewer.ReviewSkill(), issue, "pr", "topic", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	milestone, err := buildArchivePrompt(logger, cfg, root, completeMilestone(), []string{"a"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	feature, err := buildFeatureArchivePrompt(logger, cfg, root, 7, []string{"a"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	mc := git.MergeCheck{HeadSHA: "head", BaseSHA: "base"}
	procedures := map[skills.Name]string{}
	for _, name := range skills.Names() {
		procedures[name] = embeddedProcedure(t, name)
	}
	for _, tc := range []struct {
		name   string
		prompt string
		want   skills.Name
		task   bool
	}{
		{"implementation", task.implement, skills.ImplementIssue, true},
		{"review", review, skills.ReviewPR, true},
		{"review fix", buildReviewFixPrompt(task.fix, "topic", "pr", 1, 2, &runner.ReviewResult{Summary: "fix it"}), skills.FixReview, true},
		{"conflict repair", buildConflictPrompt(task.conflict, "subject", "topic", "pr", mc, 1, 2), skills.ResolveConflict, true},
		{"milestone archive", milestone.prompt, skills.ArchiveMilestone, false},
		{"feature archive", feature.prompt, skills.ArchiveMilestone, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.HasPrefix(tc.prompt, procedures[tc.want]) {
				t.Errorf("prompt does not start with the bundled %s procedure:\n%s", tc.want, tc.prompt)
			}
			for name, procedure := range procedures {
				if name != tc.want && strings.Contains(tc.prompt, procedure) {
					t.Errorf("prompt also carries the %s procedure", name)
				}
			}
			if got := strings.Contains(tc.prompt, "## GitHub Issue #9"); got != tc.task {
				t.Errorf("issue context present = %v, want %v", got, tc.task)
			}
			if got := strings.Contains(tc.prompt, `["npm","test"]`); got != (tc.task && tc.name != "review") {
				t.Errorf("declared checks present = %v", got)
			}
		})
	}
	for _, name := range skills.Names() {
		if !strings.Contains(logs.String(), "skill="+string(name)+" source=embedded") {
			t.Errorf("selected source of %s not logged:\n%s", name, logs.String())
		}
	}
	if strings.Contains(logs.String(), "# ") {
		t.Errorf("log dumps procedure contents:\n%s", logs.String())
	}
	if after := repositoryEntries(t, root); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Errorf("resolution wrote to the repository: %v", after)
	}
}

func TestPromptsPreferRepositoryProcedures(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "docs/implement.md", "EXPLICIT IMPLEMENT")
	writeFixture(t, root, skills.OverridePath(skills.ImplementIssue), "OVERRIDE IMPLEMENT")
	writeFixture(t, root, skills.OverridePath(skills.FixReview), "OVERRIDE FIX")
	writeFixture(t, root, skills.LegacyPath(skills.FixReview), "LEGACY FIX")
	writeFixture(t, root, skills.LegacyPath(skills.ResolveConflict), "LEGACY CONFLICT")
	writeFixture(t, root, skills.OverridePath(skills.ReviewPR), "OVERRIDE REVIEW")
	writeFixture(t, root, "review.md", "EXPLICIT REVIEW")
	cfg := procedureConfig()
	cfg.WorkflowSkill = "docs/implement.md"
	issue := &github.Issue{Number: 9, Title: "title"}

	task, err := buildTaskPrompts(discardLogger(), cfg, root, issue)
	if err != nil {
		t.Fatal(err)
	}
	review, err := buildReviewPrompt(discardLogger(), root, cfg.Reviewer.ReviewSkill(), issue, "pr", "topic", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Reviewer.Skill = "review.md"
	explicitReview, err := buildReviewPrompt(discardLogger(), root, cfg.Reviewer.ReviewSkill(), issue, "pr", "topic", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ prompt, want string }{
		"explicit implementation": {task.implement, "EXPLICIT IMPLEMENT\n"},
		"override fix":            {task.fix, "OVERRIDE FIX\n"},
		"legacy conflict":         {task.conflict, "LEGACY CONFLICT\n"},
		"override review":         {review, "OVERRIDE REVIEW\n"},
		"explicit review":         {explicitReview, "EXPLICIT REVIEW\n"},
	} {
		if !strings.HasPrefix(tc.prompt, tc.want) {
			t.Errorf("%s prompt = %q, want prefix %q", name, tc.prompt, tc.want)
		}
	}
}

func TestDisabledWorkersSkipTheirProcedures(t *testing.T) {
	root := t.TempDir()
	for _, name := range []skills.Name{skills.FixReview, skills.ReviewPR, skills.ArchiveMilestone} {
		writeFixture(t, root, skills.OverridePath(name), " \n")
	}
	cfg := procedureConfig()
	cfg.Reviewer, cfg.AutoArchiveOpenSpec = nil, false
	task, err := buildTaskPrompts(discardLogger(), cfg, root, &github.Issue{Number: 9})
	if err != nil {
		t.Fatalf("disabled review and archive block implementation: %v", err)
	}
	if task.implement == "" || task.conflict == "" || task.fix != "" {
		t.Errorf("task = %+v, want implementation and conflict only", task)
	}

	cfg.Reviewer = procedureConfig().Reviewer
	_, err = buildTaskPrompts(discardLogger(), cfg, root, &github.Issue{Number: 9})
	if err == nil || !strings.Contains(err.Error(), skills.OverridePath(skills.FixReview)) {
		t.Errorf("enabled review with an empty fix override: %v", err)
	}
}

func TestBrokenProcedureFailsWithItsPath(t *testing.T) {
	issue := &github.Issue{Number: 9}
	for _, tc := range []struct {
		name, path string
		setup      func(t *testing.T, root string, cfg *config.Config)
	}{
		{"missing explicit implementation", "missing.md", func(_ *testing.T, _ string, cfg *config.Config) { cfg.WorkflowSkill = "missing.md" }},
		{"empty conflict override", skills.OverridePath(skills.ResolveConflict), func(t *testing.T, root string, _ *config.Config) {
			writeFixture(t, root, skills.OverridePath(skills.ResolveConflict), "")
		}},
		{"escaping implementation path", "../outside.md", func(_ *testing.T, _ string, cfg *config.Config) { cfg.WorkflowSkill = "../outside.md" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := procedureConfig()
			tc.setup(t, root, cfg)
			if _, err := buildTaskPrompts(discardLogger(), cfg, root, issue); err == nil || !strings.Contains(err.Error(), tc.path) {
				t.Errorf("error = %v, want the path %s", err, tc.path)
			}
		})
	}
	root := t.TempDir()
	writeFixture(t, root, skills.OverridePath(skills.ArchiveMilestone), "")
	if _, err := buildArchivePrompt(discardLogger(), procedureConfig(), root, completeMilestone(), []string{"a"}, time.Now()); err == nil ||
		!strings.Contains(err.Error(), skills.OverridePath(skills.ArchiveMilestone)) {
		t.Errorf("empty archive override: %v", err)
	}
	if _, err := buildReviewPrompt(discardLogger(), root, config.SkillRef{Name: config.SkillReviewPR, Path: "gone.md"}, issue, "pr", "topic", 1, 2); err == nil ||
		!strings.Contains(err.Error(), "gone.md") {
		t.Errorf("missing explicit review skill: %v", err)
	}
}

func procedurePublished(t *testing.T, root, branch string) (*publishedRepair, *repairEnv, *[]string, github.PRSnapshot) {
	t.Helper()
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	p, calls := fakePublished(e, false, nil, publishedSHA(0))
	cfg := procedureConfig()
	cfg.Reviewer = nil
	p.buildTask = func(issue *github.Issue) (taskPrompts, error) {
		return buildTaskPrompts(discardLogger(), cfg, root, issue)
	}
	p.archiveTask = func() (taskPrompts, error) {
		skill, err := resolveProcedure(discardLogger(), cfg, root, config.RoleArchive)
		return archiveTaskPrompts(skill), err
	}
	newRepairer := p.newRepairer
	p.newRepairer = func(dir, branch, prURL, subject string, task taskPrompts, logger *slog.Logger) *conflictRepairer {
		r := newRepairer(dir, branch, prURL, subject, task, logger)
		r.task = task
		return r
	}
	s := snap("CONFLICTING", "OPEN", publishedSHA(0))
	s.HeadRefName = branch
	s.MilestoneNumber = github.ParseArchiveBranch(branch)
	return p, e, calls, s
}

func TestPublishedRepairBrokenProcedureStopsBeforeTheCoder(t *testing.T) {
	for _, tc := range []struct {
		name, branch string
		override     skills.Name
	}{
		{"issue conflict", "feat/issue-7-x", skills.ResolveConflict},
		{"archive conflict", github.ArchiveBranchName(5), skills.ArchiveMilestone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFixture(t, root, skills.OverridePath(tc.override), "")
			p, e, calls, s := procedurePublished(t, root, tc.branch)
			action, err := p.repair(context.Background(), s, &prRepairState{})
			if err == nil || !strings.Contains(err.Error(), skills.OverridePath(tc.override)) {
				t.Fatalf("action=%+v err=%v, want the override path", action, err)
			}
			if len(e.coderPrompts) != 0 || len(e.pushes) != 0 {
				t.Fatalf("coder runs=%d pushes=%v", len(e.coderPrompts), e.pushes)
			}
			for _, call := range *calls {
				if strings.HasPrefix(call, "prepare:") {
					t.Fatalf("calls = %v, want no worktree", *calls)
				}
			}
		})
	}
}

func TestPublishedArchiveRepairUsesTheArchiveProcedure(t *testing.T) {
	p, e, _, s := procedurePublished(t, t.TempDir(), github.ArchiveBranchName(5))
	action, err := p.repair(context.Background(), s, &prRepairState{})
	if err != nil || action.head != publishedSHA(1) || len(e.coderPrompts) != 1 {
		t.Fatalf("action=%+v err=%v coder=%d", action, err, len(e.coderPrompts))
	}
	if want := embeddedProcedure(t, skills.ArchiveMilestone); !strings.Contains(e.coderPrompts[0], want) {
		t.Errorf("archive conflict prompt does not carry the archive procedure:\n%s", e.coderPrompts[0])
	}
}
