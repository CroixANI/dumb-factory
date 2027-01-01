package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/testcmd"
)

func TestACPReviewLoopAfterFix(t *testing.T) {
	requireProcessTier(t)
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

func newResumeACPFixture(t *testing.T) (*resumeStepFixture, *git.BranchWorktree, string) {
	t.Helper()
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
	t.Cleanup(func() {
		if _, err := wt.Release(); err != nil {
			t.Error(err)
		}
	})
	gitFixture(t, f.clone, "remote", "set-url", "origin", "https://github.com/o/r.git")
	f.in.Decision = f.reviewDecision(f.head)
	base := gitFixture(t, f.clone, "rev-parse", reviewBaseRef)
	f.step.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		s := draftSnapshot(f.head)
		s.URL, s.HeadRefName, s.BaseSHA = rsPR, rsBranch, base
		return s, nil
	}
	return f, wt, base
}

func TestResumeACPReview(t *testing.T) {
	f, wt, base := newResumeACPFixture(t)
	rc := f.step.Config.Reviewer
	rc.Provider, rc.Transport = "agy", "acp"
	f.step.reviewACP = func(_ context.Context, p preparedReview) (*runner.ReviewResult, error) {
		if p.inventory.round != 2 || !strings.Contains(p.prompt, f.head) {
			t.Fatal("wrong resumed assignment")
		}
		return approve(), nil
	}
	res := ResumeStepResult{}
	f.step.review(context.Background(), discardLogger(), f.in, wt, &res)
	if res.Outcome != ResumeStepDone || res.Review.BaseSHA != base || res.Calls != 1 || f.reviewer.calls != 0 {
		t.Fatalf("resumed review: %+v", res)
	}
}

func TestWorkerACPUsesConfiguredHarness(t *testing.T) {
	requireProcessTier(t)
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
	binary := testcmd.Install(t, filepath.Join(t.TempDir(), "custom-agy"), "acp")
	w := issueWorker{wm: wm, cfg: &config.Config{Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "agy", Binary: binary, Transport: "acp"}}}}
	p.agent = w.cfg.Reviewer.ResolvedReviewer()
	if result, err := w.reviewACP(ctx, p); result != nil || err == nil || !strings.Contains(err.Error(), "initialize") {
		t.Fatalf("invalid peer: %+v, %v", result, err)
	}
	got, err := os.ReadFile(binary + ".args")
	if err != nil || string(got) != dir+"\nacp\n--sandbox\n--include-default-customizations=false\n" {
		t.Fatalf("launch %q: %v", got, err)
	}
}

func TestIndependentDeliveryTransports(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	wm, err := git.NewWorktreeManager(dir, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		coder, reviewer string
		wantCoderACP    bool
	}{
		{"acp", "headless", true},
		{"", "acp", false},
		{"acp", "acp", true},
	} {
		t.Run(tc.coder+"-"+tc.reviewer, func(t *testing.T) {
			cfg := &config.Config{
				Coder:    config.AgentConfig{Provider: "agy", Transport: tc.coder},
				Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "agy", Transport: tc.reviewer}},
			}
			d := New(Options{Config: cfg, Worktrees: wm, Logger: discardLogger()})
			session := d.worker.openIssueCoder(context.Background(), 1, dir)
			resume := d.worker.resumeStep(d.logger)
			if (session != nil) != tc.wantCoderACP || (resume.openIssueCoder != nil) != tc.wantCoderACP {
				t.Fatalf("issue or resumed fix selected the wrong coder for %+v", tc)
			}
			loop := d.worker.newReviewLoop(&github.Issue{Number: 1}, taskPrompts{}, dir, rsBranch, rsPR, d.logger)
			if loop.reviewerCfg.EffectiveTransport() != tc.reviewer || resume.Config.Reviewer.EffectiveTransport() != tc.reviewer {
				t.Fatalf("issue or resumed review selected the wrong reviewer for %+v", tc)
			}
		})
	}
}

func TestArchiveUsesHeadlessWithACPCoder(t *testing.T) {
	requireProcessTier(t)
	dir := t.TempDir()
	binary := testcmd.Install(t, filepath.Join(dir, "archive-agy"), "agy")
	cfg := &config.Config{Coder: config.AgentConfig{Provider: "agy", Binary: binary, Transport: "acp"}}
	d := New(Options{Config: cfg, LogDir: dir, Logger: discardLogger()})
	coder := d.archive.newCoder(archiveWorktreeName(5), d.logger)
	res, err := coder.Run(context.Background(), "archive milestone", dir)
	if err != nil || res.Status != "success" {
		t.Fatalf("archive coder result %+v, error %v", res, err)
	}
	args := testcmd.Read(filepath.Join(dir, "args.txt"))
	for _, flag := range []string{"PROMPT\n", "--output-format\nstream-json\n", "--mode\naccept-edits\n", "--sandbox\n"} {
		if !strings.Contains(args, flag) {
			t.Errorf("archive invocation missing %q in %q", flag, args)
		}
	}
}
