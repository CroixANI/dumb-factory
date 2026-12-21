package delivery

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
)

func TestACPReviewLoopAfterFix(t *testing.T) {
	for name, stale := range map[string]bool{"base moves before Ready": true, "verified approval": false} {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGH{}
			headless := &fakeReviewer{}
			coder := successCoder()
			l := newTestLoop(t, 2, headless, coder, gh)
			l.reviewerCfg.Provider, l.reviewerCfg.Transport = "agy", "acp"
			l.workDir = generateHeadlessFixture(t, 1280<<10)
			reviewGit(t, l.workDir, "branch", "-m", l.branch)
			reviewGit(t, l.workDir, "remote", "add", "origin", "https://github.com/o/r.git")
			gh.initialHead = gitFixture(t, l.workDir, "rev-parse", "HEAD")
			base := gitFixture(t, l.workDir, "rev-parse", reviewBaseRef)
			l.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				snap, err := gh.snapshot(ctx, repo, url)
				snap.BaseSHA = base
				if stale && len(gh.comments) == 2 {
					snap.BaseSHA = publishedSHA(5)
				}
				return snap, err
			}
			coder.onCall = func() {
				reviewCommit(t, l.workDir, "fixed")
				gh.pushHead = gitFixture(t, l.workDir, "rev-parse", "HEAD")
			}
			calls := 0
			l.reviewACP = func(_ context.Context, p preparedReview) (*runner.ReviewResult, error) {
				calls++
				if p.inventory.round != calls || p.inventory.head != gh.publishedHead() || len(p.prompt) > maxACPAssignment {
					t.Fatal("incorrect ACP assignment")
				}
				if calls == 1 {
					return requestChanges(), nil
				}
				return approve(), nil
			}
			want, ready := reviewApproved, 1
			if stale {
				want, ready = reviewEscalated, 0
			}
			if got := l.run(context.Background()); got != want || gh.readies != ready || len(gh.comments) != 2 || len(gh.pushes) != 1 || calls != 2 || headless.calls != 0 {
				t.Fatalf("outcome %v, reviews %d, actions %v", got, calls, gh.actionLog)
			}
		})
	}
}

func TestResumeACPReview(t *testing.T) {
	f := newResumeStepFixture(t)
	ctx := context.Background()
	gitFixture(t, f.clone, "checkout", "-qb", rsBranch, "origin/"+rsBranch)
	writeFixture(t, f.clone, "AGENTS.md", "review rules")
	writeFixture(t, f.clone, "openspec/config.yaml", "schema: spec-driven")
	gitFixture(t, f.clone, "add", "AGENTS.md", "openspec/config.yaml")
	gitFixture(t, f.clone, "commit", "-qm", "add requirements")
	gitFixture(t, f.clone, "push", "-q", "origin", rsBranch)
	f.head = gitFixture(t, f.clone, "rev-parse", "HEAD")
	gitFixture(t, f.clone, "checkout", "-q", "main")
	wt, err := f.wm.PrepareVerifiedBranch(ctx, rsWT, rsBranch, f.head)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := wt.Release(); err != nil {
			t.Error(err)
		}
	}()
	gitFixture(t, f.clone, "remote", "set-url", "origin", "https://github.com/o/r.git")
	f.in.Decision = f.reviewDecision(f.head)
	rc := f.step.Config.Reviewer
	rc.Provider, rc.Transport = "agy", "acp"
	base := gitFixture(t, f.clone, "rev-parse", reviewBaseRef)
	f.step.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := draftSnapshot(f.head)
		s.URL, s.HeadRefName, s.BaseSHA = rsPR, rsBranch, base
		return s, nil
	}
	f.step.reviewACP = func(_ context.Context, p preparedReview) (*runner.ReviewResult, error) {
		if p.inventory.round != 2 || !strings.Contains(p.prompt, f.head) {
			t.Fatal("wrong resumed assignment")
		}
		return approve(), nil
	}
	res := ResumeStepResult{}
	f.step.review(ctx, discardLogger(), f.in, wt, &res)
	if res.Outcome != ResumeStepDone || res.Review.BaseSHA != base || res.Calls != 1 || f.reviewer.calls != 0 {
		t.Fatalf("resumed review: %+v", res)
	}
}

func TestWorkerACPRequiresIsolatedLauncher(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	reviewFixture(t, dir)
	a := acpFixture(t, dir)
	p, err := a.prepareACP(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	wm, err := git.NewWorktreeManager(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	w := issueWorker{wm: wm, cfg: &config.Config{Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "agy", Binary: "custom-agy", Model: "m", Effort: "high"}, Transport: "acp"}}}
	if result, err := w.reviewACP(ctx, p); result != nil || err == nil || !strings.Contains(err.Error(), "read-only isolation unavailable") {
		t.Fatalf("unqualified launcher: %+v, %v", result, err)
	}
	denied := errors.New("launcher refused")
	w.acpSandbox = func(_ context.Context, turn acp.Attempt, args ...string) (*exec.Cmd, error) {
		if turn.Binary != "custom-agy" || turn.Model != "m" || turn.Effort != "high" || turn.Head != a.head || turn.Assignment != p.prompt || !slices.Equal(args, []string{"acp", "--sandbox"}) {
			t.Fatal("incorrect ACP launch")
		}
		return nil, denied
	}
	if result, err := w.reviewACP(ctx, p); result != nil || !errors.Is(err, denied) {
		t.Fatalf("refused launcher: %+v, %v", result, err)
	}
}
