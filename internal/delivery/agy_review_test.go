package delivery

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
)

func reviewGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func reviewFixture(t *testing.T, dir string) {
	t.Helper()
	requireProcessTier(t)
	reviewGit(t, dir, "init", "-q")
	reviewGit(t, dir, "config", "user.name", "Test")
	reviewGit(t, dir, "config", "user.email", "test@example.org")
	reviewGit(t, dir, "config", "commit.gpgsign", "false")
	for file, body := range map[string]string{
		"AGENTS.md":                          "project rules",
		"openspec/config.yaml":               "schema: spec-driven",
		"openspec/changes/example/design.md": "design evidence",
		"private.md":                         "must stay out",
		"sample.txt":                         "original",
	} {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reviewGit(t, dir, "add", ".")
	reviewGit(t, dir, "commit", "-qm", "base")
	reviewGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	reviewCommit(t, dir, "first")
}

func reviewCommit(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(content+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, dir, "commit", "-qam", "change "+content[:min(len(content), 12)])
}

func TestAgyReviewRefreshesEvidence(t *testing.T) {
	requireProcessTier(t)
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 2, rev, successCoder(), gh)
	l.reviewerCfg.Provider = "agy"
	l.issue.Body = "openspec/changes/example/design.md openspec/changes/example/design.md openspec/changes/../../private.md"
	reviewFixture(t, l.workDir)
	coder := l.newCoder
	l.newCoder = func(round int) runner.Coder { reviewCommit(t, l.workDir, "second"); return coder(round) }
	if got := l.run(context.Background()); got != reviewApproved || len(rev.prompts) != 2 {
		t.Fatalf("outcome %v prompts %d", got, len(rev.prompts))
	}
	for i, content := range []string{"first", "second"} {
		p := rev.prompts[i]
		for _, want := range []string{"Do not call tools", "REVIEW SKILL", "project rules", "schema: spec-driven", "Worktree status", "change " + content, "-original", "+" + content} {
			if !strings.Contains(p, want) {
				t.Errorf("round %d missing %q", i+1, want)
			}
		}
		if strings.Count(p, "design evidence") != 1 || strings.Contains(p, "must stay out") {
			t.Fatal("unexpected document selection")
		}
	}
	if strings.Contains(rev.prompts[1], "+first") {
		t.Fatal("stale first-round patch")
	}
}

func TestAgyReviewFailsClosed(t *testing.T) {
	requireProcessTier(t)
	for _, tc := range []string{"missing base", "missing spec", "oversize", "empty", "binary", "canceled"} {
		t.Run(tc, func(t *testing.T) {
			rev := &fakeReviewer{}
			gh := &fakeGH{}
			l := newTestLoop(t, 1, rev, successCoder(), gh)
			l.reviewerCfg.Provider = "antigravity"
			reviewFixture(t, l.workDir)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch tc {
			case "missing base":
				reviewGit(t, l.workDir, "update-ref", "-d", "refs/remotes/origin/main")
			case "missing spec":
				l.issue.Body = "openspec/changes/absent/tasks.md"
			case "empty":
				reviewGit(t, l.workDir, "update-ref", "refs/remotes/origin/main", "HEAD")
			case "binary":
				reviewCommit(t, l.workDir, "binary-data-123\x00")
			case "oversize":
				reviewCommit(t, l.workDir, strings.Repeat("X", maxAgyReviewBytes))
			case "canceled":
				cancel()
				if _, err := agyReviewPrompt(ctx, l.workDir, "review", ""); err == nil {
					t.Fatal("expected cancellation")
				}
				return
			}
			if got := l.run(ctx); got != reviewEscalated || rev.calls != 0 || gh.readies != 0 {
				t.Fatalf("unsafe outcome %v", got)
			}
			if len(gh.comments) != 1 || strings.Contains(gh.comments[0], l.workDir) {
				t.Fatal("expected private diagnostics")
			}
		})
	}
}

func untrackReviewRules(t *testing.T, dir string, files ...string) {
	t.Helper()
	reviewGit(t, dir, append([]string{"rm", "-q", "--"}, files...)...)
	reviewGit(t, dir, "commit", "-qm", "drop rules")
	reviewGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	reviewCommit(t, dir, "without rules")
}

func TestAgyReviewWithoutTrackedRules(t *testing.T) {
	requireProcessTier(t)
	for _, tc := range []struct {
		name      string
		untracked []string
		want      []string
		absent    []string
	}{
		{"no rule files", []string{"AGENTS.md", "openspec/config.yaml"}, nil, []string{"## AGENTS.md", "project rules", "## openspec/config.yaml", "schema: spec-driven"}},
		{"no OpenSpec config", []string{"openspec/config.yaml"}, []string{"## AGENTS.md", "project rules"}, []string{"## openspec/config.yaml", "schema: spec-driven"}},
		{"no agent rules", []string{"AGENTS.md"}, []string{"## openspec/config.yaml", "schema: spec-driven"}, []string{"## AGENTS.md", "project rules"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			gh := &fakeGH{}
			l := newTestLoop(t, 1, rev, successCoder(), gh)
			l.reviewerCfg.Provider = "agy"
			l.issue.Body = "openspec/changes/example/design.md"
			reviewFixture(t, l.workDir)
			untrackReviewRules(t, l.workDir, tc.untracked...)
			for _, file := range tc.untracked {
				if err := os.WriteFile(filepath.Join(l.workDir, file), []byte("untracked rules\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if got := l.run(context.Background()); got != reviewApproved || len(rev.prompts) != 1 {
				t.Fatalf("outcome %v prompts %d", got, len(rev.prompts))
			}
			p := rev.prompts[0]
			for _, want := range append([]string{"design evidence", "change without rule", "+without rules"}, tc.want...) {
				if !strings.Contains(p, want) {
					t.Errorf("missing %q", want)
				}
			}
			for _, absent := range append([]string{"untracked rules"}, tc.absent...) {
				if strings.Contains(p, absent) {
					t.Errorf("unexpected %q", absent)
				}
			}
		})
	}
}

func TestAgyReviewWithoutRulesFailsOnMissingSpec(t *testing.T) {
	requireProcessTier(t)
	rev := &fakeReviewer{}
	gh := &fakeGH{}
	l := newTestLoop(t, 1, rev, successCoder(), gh)
	l.reviewerCfg.Provider = "agy"
	l.issue.Body = "openspec/changes/example/design.md openspec/changes/absent/tasks.md"
	reviewFixture(t, l.workDir)
	untrackReviewRules(t, l.workDir, "AGENTS.md", "openspec/config.yaml")
	if _, err := agyReviewPrompt(context.Background(), l.workDir, "review", l.issue.Body); err == nil || !strings.Contains(err.Error(), "openspec/changes/absent/tasks.md") {
		t.Fatalf("missing document diagnostic: %v", err)
	}
	if got := l.run(context.Background()); got != reviewEscalated || rev.calls != 0 || gh.readies != 0 {
		t.Fatalf("unsafe outcome %v", got)
	}
	if len(gh.comments) != 1 || strings.Contains(gh.comments[0], l.workDir) {
		t.Fatal("expected private diagnostics")
	}
}

func TestAgyEvidenceBeyondArgumentLimit(t *testing.T) {
	requireProcessTier(t)
	dir := t.TempDir()
	reviewFixture(t, dir)
	content := strings.Repeat("abcdef", 25000) + "tail-marker"
	reviewCommit(t, dir, content)
	p, err := agyReviewPrompt(context.Background(), dir, "review", "")
	if err != nil || !strings.Contains(p, "+"+content) {
		t.Fatalf("large diff missing or truncated: %v", err)
	}
	reviewCommit(t, dir, strings.Repeat("X", maxAgyReviewBytes))
	if _, err := agyReviewPrompt(context.Background(), dir, "review", ""); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("missing size diagnostic: %v", err)
	}
}
