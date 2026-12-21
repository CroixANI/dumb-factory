package delivery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
)

// These tests run the resume step against real local Git: a bare origin, a
// clone, the real worktree manager and the real checkout, ancestry and
// OpenSpec mark checks. Only the harnesses, the revalidation and the
// checkpoint are fakes.

const (
	rsBranch = "feat/issue-97-x"
	rsPR     = "https://github.com/o/r/pull/116"
	rsWT     = "resume-pr-116"
)

// githubOrigin answers the origin identity reads as the GitHub repository the
// step is configured for; every other git command runs for real.
func githubOrigin(ctx context.Context, dir string, args ...string) (string, error) {
	if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
		return "https://github.com/o/r.git", nil
	}
	return hostcmd.Git(ctx, dir, args...)
}

// fakeResumeCheckpoint records what the step saves.
type fakeResumeCheckpoint struct {
	mu                sync.Mutex
	started           []ResumeDecision
	done              []ResumeStepResult
	startErr, doneErr error
	// onStart runs after the intent was saved, like a change that lands
	// while the step prepares its checkout.
	onStart func()
}

func (c *fakeResumeCheckpoint) StepStarted(_ context.Context, d ResumeDecision) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.startErr != nil {
		return c.startErr
	}
	c.started = append(c.started, d)
	if c.onStart != nil {
		c.onStart()
	}
	return nil
}

func (c *fakeResumeCheckpoint) StepDone(_ context.Context, _ ResumeDecision, r ResumeStepResult) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.doneErr != nil {
		return c.doneErr
	}
	c.done = append(c.done, r)
	return nil
}

type resumeStepFixture struct {
	t                   *testing.T
	root, remote, clone string
	head                string
	wm                  *git.WorktreeManager
	step                *ResumeStep
	in                  ResumeStepInput
	cp                  *fakeResumeCheckpoint
	coder               *scriptedCoder
	reviewer            *fakeReviewer
	waits               int
	// authorize answers the nth revalidation (from 1); the default returns
	// the authorized decision.
	authorize func(n int) (ResumeDecision, error)
	auths     int
}

func newResumeStepFixture(t *testing.T) *resumeStepFixture {
	t.Helper()
	gittest.Isolate(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root := t.TempDir()
	seed, remote, clone := filepath.Join(root, "seed"), filepath.Join(root, "remote.git"), filepath.Join(root, "clone")
	if err := os.Mkdir(seed, 0o750); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, seed, "init", "-q", "-b", "main")
	writeFixture(t, seed, fixtureTasks, "- [ ] 1.1 Done\n- [ ] 1.2 Open\n")
	writeFixture(t, seed, "README.md", "hello\n")
	gitFixture(t, seed, "add", "-A")
	gitFixture(t, seed, "commit", "-q", "-m", "base")
	gitFixture(t, root, "clone", "-q", "--bare", seed, remote)
	gitFixture(t, root, "clone", "-q", remote, clone)

	gitFixture(t, clone, "checkout", "-q", "-b", rsBranch)
	writeFixture(t, clone, fixtureTasks, "- [x] 1.1 Done\n- [ ] 1.2 Open\n")
	writeFixture(t, clone, "feature.txt", "feature\n")
	gitFixture(t, clone, "add", "-A")
	gitFixture(t, clone, "commit", "-q", "-m", "implement #97")
	gitFixture(t, clone, "push", "-q", "origin", rsBranch)
	head := gitFixture(t, clone, "rev-parse", "HEAD")
	gitFixture(t, clone, "checkout", "-q", "main")
	gitFixture(t, clone, "branch", "-q", "-D", rsBranch)
	writeFixture(t, clone, "skill.md", "WORKFLOW SKILL")
	writeFixture(t, clone, ".agents/skills/review-pr/SKILL.md", "REVIEW SKILL")

	wm, err := git.NewWorktreeManager(clone, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	f := &resumeStepFixture{t: t, root: root, remote: remote, clone: clone, head: head, wm: wm, cp: &fakeResumeCheckpoint{}}
	cfg := &config.Config{
		Repo: "o/r", WorkflowSkill: "skill.md",
		Coder:    config.AgentConfig{Provider: "claude"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex", Model: "m1"}, MaxRounds: 3},
	}
	f.coder = &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
		return nil, errors.New("unexpected coder call")
	}}
	f.reviewer = &fakeReviewer{}
	f.step = &ResumeStep{
		Config: cfg, RepoRoot: clone, Worktrees: wm, Git: githubOrigin,
		NewCoder:      func(int) runner.Coder { return f.coder },
		NewReviewer:   func(int) runner.Reviewer { return f.reviewer },
		CoderProvider: "claude",
		WaitProvider:  func(ctx context.Context, _ string) error { f.waits++; return ctx.Err() },
		RetryDelay:    time.Millisecond,
		Logger:        discardLogger(),
	}
	f.in = ResumeStepInput{
		Decision: f.fixDecision(), PRURL: rsPR, Branch: rsBranch,
		Issue: &github.Issue{Number: 97, Title: "Do X", Body: "issue body"},
		Authorize: func(context.Context) (ResumeDecision, error) {
			f.auths++
			if f.authorize != nil {
				return f.authorize(f.auths)
			}
			return f.in.Decision, nil
		},
		Checkpoint: f.cp,
	}
	return f
}

// fixDecision is the legacy #116 step: the request for changes of round 1/3
// at the reviewed head, fixed by the Developer.
func (f *resumeStepFixture) fixDecision() ResumeDecision {
	return legacyDecision(LegacyReview{
		Round: 1, RecordedMax: 3, Max: 3, Failure: LegacyFixFailed, Provider: "codex", Model: "m1", HeadSHA: f.head,
		Verdict: runner.VerdictRequestChanges, Summary: "missing tests",
		Findings: []runner.ReviewComment{{File: "main.go", Line: 42, Severity: "blocker", Comment: "add a test for X"}},
	})
}

// reviewDecision is the review of round 2 of head.
func (f *resumeStepFixture) reviewDecision(head string) ResumeDecision {
	return ResumeDecision{Action: ResumeActionReview, Round: 2, MaxRounds: 3, RecordedMax: 3, HeadSHA: head}
}

func (f *resumeStepFixture) run(ctx context.Context) ResumeStepResult { return f.step.Run(ctx, f.in) }

func (f *resumeStepFixture) wtPath() string { return f.wm.NamedWorktreePath(rsWT) }

func (f *resumeStepFixture) remoteHead() string {
	return gitFixture(f.t, f.remote, "rev-parse", "refs/heads/"+rsBranch)
}

// pushOther advances the remote branch from another clone, like a person.
func (f *resumeStepFixture) pushOther(file, content string) string {
	f.t.Helper()
	other := filepath.Join(f.t.TempDir(), "other")
	gitFixture(f.t, f.root, "clone", "-q", f.remote, other)
	gitFixture(f.t, other, "checkout", "-q", "-b", rsBranch, "origin/"+rsBranch)
	writeFixture(f.t, other, file, content)
	gitFixture(f.t, other, "add", "-A")
	gitFixture(f.t, other, "commit", "-q", "-m", "change "+file)
	gitFixture(f.t, other, "push", "-q", "origin", rsBranch)
	return gitFixture(f.t, other, "rev-parse", "HEAD")
}

// commitFix commits one new file in dir like a coder.
func commitFix(t *testing.T, dir, file string) {
	t.Helper()
	writeFixture(t, dir, file, "fixed\n")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "fix "+file)
}

func fixSuccess() (*runner.CoderResult, error) {
	return &runner.CoderResult{Status: "success", Branch: strPtr(rsBranch)}, nil
}

func (f *resumeStepFixture) coderDoes(step func(n int, prompt, dir string) (*runner.CoderResult, error)) {
	f.coder.step = step
}

func (f *resumeStepFixture) assertNothingPublished() {
	f.t.Helper()
	if got := f.remoteHead(); got != f.head {
		f.t.Errorf("remote branch moved to %s, want %s", got, f.head)
	}
}

func (f *resumeStepFixture) assertGone(path string) {
	f.t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		f.t.Errorf("%s still exists: %v", path, err)
	}
}

func wantOutcome(t *testing.T, res ResumeStepResult, outcome ResumeStepOutcome, reason ResumeStepReason) {
	t.Helper()
	if res.Outcome != outcome || res.Reason != reason {
		t.Fatalf("outcome = %s/%s (%v), want %s/%s", res.Outcome, res.Reason, res.Err, outcome, reason)
	}
}

func TestResumeStepFixLegacyRound1(t *testing.T) {
	f := newResumeStepFixture(t)
	var dirs []string
	f.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) {
		dirs = append(dirs, dir)
		for _, want := range []string{"WORKFLOW SKILL", "## GitHub Issue #97", "Review fix (after review round 1/3)", "add a test for X", rsBranch, rsPR} {
			if !strings.Contains(prompt, want) {
				t.Errorf("fix prompt lacks %q", want)
			}
		}
		if strings.Contains(prompt, "Resuming after a provider quota pause") {
			t.Error("a first fix call carries the continuation")
		}
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})

	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	if res.Action != ResumeActionFix || res.Round != 1 || res.HeadSHA != f.head || res.Calls != 1 || res.Waits != 0 {
		t.Fatalf("result = %+v", res)
	}
	// The commit is a clean forward commit of the reviewed head, unpublished,
	// held by a local ref, and the OpenSpec mark of the branch survived.
	if res.FixSHA == "" || res.FixSHA == f.head || gitFixture(t, f.clone, "rev-parse", res.PreservedRef) != res.FixSHA {
		t.Fatalf("fix commit %q, ref %q", res.FixSHA, res.PreservedRef)
	}
	gitFixture(t, f.clone, "merge-base", "--is-ancestor", f.head, res.FixSHA)
	if tasks := gitFixture(t, f.clone, "show", res.FixSHA+":"+fixtureTasks); !strings.Contains(tasks, "[x] 1.1") {
		t.Errorf("OpenSpec mark lost: %q", tasks)
	}
	f.assertNothingPublished()
	f.assertGone(f.wtPath())
	if len(dirs) != 1 || dirs[0] != f.wtPath() {
		t.Errorf("coder ran in %v, want the resume worktree", dirs)
	}
	if res.Retained != nil || len(f.cp.started) != 1 || len(f.cp.done) != 1 || f.cp.done[0].FixSHA != res.FixSHA || f.auths != 3 {
		t.Errorf("retained=%v started=%d done=%d authorizations=%d", res.Retained, len(f.cp.started), len(f.cp.done), f.auths)
	}
}

func TestResumeStepFixRejectsNonGenuineCommits(t *testing.T) {
	for name, tc := range map[string]struct {
		work   func(t *testing.T, dir string)
		reason string
	}{
		"no commit": {func(*testing.T, string) {}, "made no commit"},
		"empty commit": {func(t *testing.T, dir string) {
			gitFixture(t, dir, "commit", "-q", "--allow-empty", "-m", "nothing")
		}, "changes no file"},
		"lost OpenSpec mark": {func(t *testing.T, dir string) {
			writeFixture(t, dir, fixtureTasks, "- [ ] 1.1 Done\n- [ ] 1.2 Open\n")
			gitFixture(t, dir, "commit", "-q", "-am", "untick")
		}, "task completions lost"},
		"conflict marker": {func(t *testing.T, dir string) {
			writeFixture(t, dir, "x.txt", "<<<<<<< ours\na\n=======\nb\n>>>>>>> theirs\n")
			gitFixture(t, dir, "add", "-A")
			gitFixture(t, dir, "commit", "-q", "-m", "markers")
		}, "conflict markers"},
		"rewritten history": {func(t *testing.T, dir string) {
			gitFixture(t, dir, "reset", "-q", "--hard", "origin/main")
			writeFixture(t, dir, "x.txt", "other\n")
			gitFixture(t, dir, "add", "-A")
			gitFixture(t, dir, "commit", "-q", "-m", "rewrite")
		}, "does not contain"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeStepFixture(t)
			f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
				tc.work(t, dir)
				return fixSuccess()
			})
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
			if !strings.Contains(res.Err.Error(), tc.reason) {
				t.Errorf("err = %v, want %q", res.Err, tc.reason)
			}
			if res.FixSHA != "" || len(f.cp.done) != 0 {
				t.Errorf("a rejected commit was reported: %q, saved %d", res.FixSHA, len(f.cp.done))
			}
			f.assertNothingPublished()
		})
	}
}

func TestResumeStepFixRefusesBadCoderResults(t *testing.T) {
	for name, tc := range map[string]struct {
		resp *runner.CoderResult
	}{
		"unsuccessful": {&runner.CoderResult{Status: "failed", Branch: strPtr(rsBranch)}},
		"other branch": {&runner.CoderResult{Status: "success", Branch: strPtr("feat/other")}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeStepFixture(t)
			f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
				commitFix(t, dir, "fix.txt")
				return tc.resp, nil
			})
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
			if res.FixSHA != "" || len(f.cp.done) != 0 {
				t.Errorf("fix reported: %q", res.FixSHA)
			}
			// The local commit is not lost: it is saved under a ref.
			if res.PreservedRef == "" {
				t.Error("the unpublished commit is not preserved")
			}
		})
	}
}

func TestResumeStepFixDirtyWorkIsRetained(t *testing.T) {
	f := newResumeStepFixture(t)
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		writeFixture(t, dir, "wip.txt", "unfinished\n")
		return fixSuccess()
	})
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
	if res.Retained == nil || res.Retained.Path != f.wtPath() {
		t.Fatalf("retained = %v, want the resume worktree", res.Retained)
	}
	if b, err := os.ReadFile(filepath.Join(f.wtPath(), "wip.txt")); err != nil || string(b) != "unfinished\n" {
		t.Errorf("dirty work lost: %q %v", b, err)
	}
	// A new attempt never replaces the retained checkout.
	again := f.run(context.Background())
	wantOutcome(t, again, ResumeStepRefused, ResumeStepCheckout)
	if f.coder.calls() != 1 {
		t.Errorf("coder calls = %d, want 1", f.coder.calls())
	}
	if _, err := os.Stat(filepath.Join(f.wtPath(), "wip.txt")); err != nil {
		t.Errorf("dirty work lost by the second attempt: %v", err)
	}
}

func TestResumeStepFixWrongBranchIsRetained(t *testing.T) {
	f := newResumeStepFixture(t)
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		gitFixture(t, dir, "checkout", "-q", "-b", "feat/other")
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
	if res.FixSHA != "" || res.Retained == nil {
		t.Fatalf("fix=%q retained=%v; want no fix and a retained checkout", res.FixSHA, res.Retained)
	}
	f.assertNothingPublished()
}

func TestResumeStepReviewRound2(t *testing.T) {
	f := newResumeStepFixture(t)
	fix := f.pushOther("fix.txt", "fixed\n")
	f.in.Decision = f.reviewDecision(fix)
	f.reviewer.results = []*runner.ReviewResult{requestChanges()}

	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	if res.Review == nil || res.Review.Verdict != runner.VerdictRequestChanges || res.Provider != "codex" || res.Model != "m1" {
		t.Fatalf("review = %+v %s/%s", res.Review, res.Provider, res.Model)
	}
	if res.Round != 2 || res.HeadSHA != fix || res.Calls != 1 || res.FixSHA != "" || res.PreservedRef != "" {
		t.Fatalf("result = %+v", res)
	}
	for _, want := range []string{"REVIEW SKILL", "## Review round 2/3", rsPR, rsBranch, "## GitHub Issue #97"} {
		if len(f.reviewer.prompts) != 1 || !strings.Contains(f.reviewer.prompts[0], want) {
			t.Errorf("review prompt lacks %q: %q", want, f.reviewer.prompts)
		}
	}
	f.assertGone(f.wtPath())
	if len(f.cp.started) != 1 || len(f.cp.done) != 1 || f.cp.done[0].Review != res.Review {
		t.Errorf("checkpoint started=%d done=%d", len(f.cp.started), len(f.cp.done))
	}
	if gitFixture(t, f.remote, "rev-parse", "refs/heads/"+rsBranch) != fix {
		t.Error("the remote branch moved")
	}
}

// TestResumeStepFixThenReviewOfTheFix follows #116 across both steps: the
// Developer fix of round 1/3, the exact commit published later by a person or
// the next task (here a plain fast-forward push of the saved commit), and the
// review of round 2/3 on the new head in a fresh worktree of the same name.
func TestResumeStepFixThenReviewOfTheFix(t *testing.T) {
	f := newResumeStepFixture(t)
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	fix := f.run(context.Background())
	wantOutcome(t, fix, ResumeStepDone, "")

	// The saved commit is exactly what a later publication pushes.
	gitFixture(t, f.clone, "push", "-q", "origin", fix.FixSHA+":refs/heads/"+rsBranch)
	if f.remoteHead() != fix.FixSHA {
		t.Fatalf("remote head %s, want the fix commit %s", f.remoteHead(), fix.FixSHA)
	}

	f.in.Decision = f.reviewDecision(fix.FixSHA)
	f.reviewer.results = []*runner.ReviewResult{approve()}
	review := f.run(context.Background())
	wantOutcome(t, review, ResumeStepDone, "")
	if review.Round != 2 || review.Review.Verdict != runner.VerdictApprove || len(f.cp.started) != 2 || len(f.cp.done) != 2 {
		t.Fatalf("review = %+v started=%d done=%d", review, len(f.cp.started), len(f.cp.done))
	}
	f.assertGone(f.wtPath())
}

func TestResumeStepReviewChangedCheckoutVoidsVerdict(t *testing.T) {
	f := newResumeStepFixture(t)
	f.in.Decision = f.reviewDecision(f.head)
	f.reviewer.results = []*runner.ReviewResult{approve()}
	f.reviewer.onCall = func() { writeFixture(t, f.wtPath(), "edited.txt", "a read-only reviewer wrote this\n") }

	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
	if res.Review != nil || len(f.cp.done) != 0 {
		t.Errorf("a verdict of a changed checkout was reported")
	}
	if res.Retained == nil || res.Retained.Path != f.wtPath() {
		t.Errorf("retained = %v", res.Retained)
	}
}

func TestResumeStepReviewRejectsInvalidVerdict(t *testing.T) {
	f := newResumeStepFixture(t)
	f.in.Decision = f.reviewDecision(f.head)
	f.reviewer.results = []*runner.ReviewResult{{Verdict: "maybe"}}
	wantOutcome(t, f.run(context.Background()), ResumeStepFailed, ResumeStepBadResult)
	f.assertGone(f.wtPath())
}

func TestResumeStepRejectsApprovalWithUnknownSeverity(t *testing.T) {
	f := newResumeStepFixture(t)
	f.in.Decision = f.reviewDecision(f.head)
	result := approve()
	result.Comments = []runner.ReviewComment{{File: "a.go", Severity: "high", Comment: "bug"}}
	f.reviewer.results = []*runner.ReviewResult{result}
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
	if res.Review != nil || len(f.cp.done) != 0 {
		t.Fatal("invalid approval was returned or checkpointed")
	}
}

func TestResumeStepReviewHarnessFailureEscalatesNothing(t *testing.T) {
	f := newResumeStepFixture(t)
	f.in.Decision = f.reviewDecision(f.head)
	f.reviewer.errs = []error{errors.New("reviewer crashed")}
	f.reviewer.results = []*runner.ReviewResult{nil}
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepHarness)
	if len(f.cp.done) != 0 || f.waits != 0 {
		t.Errorf("done=%d waits=%d", len(f.cp.done), f.waits)
	}
}

func TestResumeStepFixQuotaPauseKeepsRoundWorktreeAndEdits(t *testing.T) {
	for name, tc := range map[string]struct {
		first        error
		continuation bool
	}{
		"interrupted attempt": {quotaErr(time.Time{}), true},
		"skipped call":        {skipped("claude", nil), false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeStepFixture(t)
			var dirs, prompts []string
			f.coderDoes(func(n int, prompt, dir string) (*runner.CoderResult, error) {
				dirs, prompts = append(dirs, dir), append(prompts, prompt)
				if n == 1 {
					if !errors.Is(tc.first, errProviderPaused) {
						writeFixture(t, dir, "partial.txt", "half\n")
					}
					return nil, tc.first
				}
				if !errors.Is(tc.first, errProviderPaused) {
					if b, err := os.ReadFile(filepath.Join(dir, "partial.txt")); err != nil || string(b) != "half\n" {
						t.Errorf("partial edits lost across the pause: %q %v", b, err)
					}
				}
				commitFix(t, dir, "fix.txt")
				return fixSuccess()
			})
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepDone, "")
			if res.Calls != 2 || res.Waits != 1 || f.waits != 1 || f.auths != 4 {
				t.Fatalf("calls=%d waits=%d provider waits=%d authorizations=%d", res.Calls, res.Waits, f.waits, f.auths)
			}
			if dirs[0] != dirs[1] || res.Round != 1 || len(f.cp.started) != 1 {
				t.Errorf("worktrees %v round %d started %d: want one worktree, round and intent", dirs, res.Round, len(f.cp.started))
			}
			if got := strings.Contains(prompts[1], "Resuming after a provider quota pause"); got != tc.continuation {
				t.Errorf("continuation = %t, want %t", got, tc.continuation)
			}
			if strings.Contains(prompts[0], "Resuming after") {
				t.Error("the first call carries the continuation")
			}
			f.assertNothingPublished()
		})
	}
}

func TestResumeStepStandalonePauseRetainsPartialFix(t *testing.T) {
	f := newResumeStepFixture(t)
	f.step.WaitProvider = nil
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		writeFixture(t, dir, "partial.txt", "half\n")
		return nil, quotaErr(time.Time{})
	})
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepPaused, ResumeStepQuota)
	if res.Retained == nil || res.Retained.Path != f.wtPath() {
		t.Fatalf("retained = %v, want the resume worktree with the partial fix", res.Retained)
	}
	if _, err := os.Stat(filepath.Join(f.wtPath(), "partial.txt")); err != nil {
		t.Errorf("partial edits lost: %v", err)
	}
	if f.auths != 2 || len(f.cp.done) != 0 || len(f.cp.started) != 1 {
		t.Errorf("authorizations=%d started=%d done=%d; a pause keeps the intent and saves no result", f.auths, len(f.cp.started), len(f.cp.done))
	}
	f.assertNothingPublished()
}

func TestResumeStepOnceGateSkipsLaterCalls(t *testing.T) {
	f := newResumeStepFixture(t)
	gate := newProviderGate(nil, nil, true, "claude", discardLogger())
	f.step.WaitProvider = nil
	f.step.NewCoder = func(int) runner.Coder {
		return gatedCoder{gate: gate, inner: f.coder, provider: "claude", role: roleFix}
	}
	f.coderDoes(func(int, string, string) (*runner.CoderResult, error) { return nil, quotaErr(time.Time{}) })
	wantOutcome(t, f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
	wantOutcome(t, f.run(context.Background()), ResumeStepPaused, ResumeStepQuota)
	if f.coder.calls() != 1 {
		t.Errorf("harness calls = %d, want the second skipped by the exhausted provider", f.coder.calls())
	}
	f.assertGone(f.wtPath())
}

func TestResumeStepPauseThenDriftStopsWithoutRepeatingTheCall(t *testing.T) {
	f := newResumeStepFixture(t)
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		writeFixture(t, dir, "partial.txt", "half\n")
		return nil, quotaErr(time.Time{})
	})
	f.authorize = func(n int) (ResumeDecision, error) {
		if n <= 2 { // the start and the first dispatch
			return f.in.Decision, nil
		}
		d := f.in.Decision
		d.HeadSHA = strings.Repeat("a", 40) // somebody pushed during the pause
		return d, nil
	}
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepRefused, ResumeStepDrift)
	if f.coder.calls() != 1 || res.Retained == nil {
		t.Fatalf("coder calls=%d retained=%v; want one call and the partial fix kept", f.coder.calls(), res.Retained)
	}
	if _, err := os.Stat(filepath.Join(f.wtPath(), "partial.txt")); err != nil {
		t.Errorf("partial edits lost: %v", err)
	}
}

func TestResumeStepPauseRevalidationRetriesUnreadableState(t *testing.T) {
	f := newResumeStepFixture(t)
	f.coderDoes(func(n int, _, dir string) (*runner.CoderResult, error) {
		if n == 1 {
			return nil, quotaErr(time.Time{})
		}
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	f.authorize = func(n int) (ResumeDecision, error) {
		if n == 3 || n == 4 {
			return ResumeDecision{}, errors.New("gh is down")
		}
		return f.in.Decision, nil
	}
	wantOutcome(t, f.run(context.Background()), ResumeStepDone, "")
	if f.auths != 6 || f.coder.calls() != 2 {
		t.Errorf("authorizations=%d coder calls=%d", f.auths, f.coder.calls())
	}
}

func TestResumeStepCancellation(t *testing.T) {
	t.Run("during the harness with a commit", func(t *testing.T) {
		f := newResumeStepFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			commitFix(t, dir, "fix.txt")
			cancel()
			return nil, context.Canceled
		})
		res := f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		// A killed harness may have left a child writing: the checkout is kept
		// untouched with the committed work in it, not released or removed.
		if res.Retained == nil || res.Retained.Path != f.wtPath() || f.coder.calls() != 1 {
			t.Fatalf("retained=%v calls=%d", res.Retained, f.coder.calls())
		}
		if got := gitFixture(t, f.wtPath(), "log", "-1", "--format=%s"); got != "fix fix.txt" {
			t.Errorf("the committed work changed: %q", got)
		}
		f.assertNothingPublished()
	})
	t.Run("while waiting with partial edits", func(t *testing.T) {
		f := newResumeStepFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.step.WaitProvider = func(ctx context.Context, _ string) error { cancel(); return ctx.Err() }
		f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			writeFixture(t, dir, "partial.txt", "half\n")
			return nil, quotaErr(time.Time{})
		})
		res := f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		if res.Retained == nil || f.coder.calls() != 1 {
			t.Errorf("retained=%v calls=%d", res.Retained, f.coder.calls())
		}
		if _, err := os.Stat(filepath.Join(f.wtPath(), "partial.txt")); err != nil {
			t.Errorf("partial edits lost: %v", err)
		}
	})
	t.Run("before anything ran", func(t *testing.T) {
		f := newResumeStepFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		wantOutcome(t, f.run(ctx), ResumeStepCanceled, ResumeStepStopRequested)
		if f.auths != 0 || len(f.cp.started) != 0 {
			t.Errorf("authorizations=%d started=%d", f.auths, len(f.cp.started))
		}
	})
}

func TestResumeStepRefusesBeforeAnyEffect(t *testing.T) {
	refusal := &ResumeRefusal{Code: ResumeRefusedHumanHold, Detail: "needs-human-review label is present"}
	for name, tc := range map[string]struct {
		authorize func(f *resumeStepFixture, n int) (ResumeDecision, error)
		reason    ResumeStepReason
	}{
		"refused": {func(*resumeStepFixture, int) (ResumeDecision, error) { return ResumeDecision{}, refusal }, ResumeStepUnauthorized},
		"unreadable": {func(*resumeStepFixture, int) (ResumeDecision, error) {
			return ResumeDecision{}, errors.New("gh is down")
		}, ResumeStepUnauthorized},
		"another step": {func(f *resumeStepFixture, _ int) (ResumeDecision, error) {
			d := f.in.Decision
			d.Round = 2
			return d, nil
		}, ResumeStepDrift},
		"another review": {func(f *resumeStepFixture, _ int) (ResumeDecision, error) {
			d := f.in.Decision
			d.Review = &runner.ReviewResult{Verdict: runner.VerdictRequestChanges, Summary: "other"}
			return d, nil
		}, ResumeStepDrift},
		"another handoff": {func(f *resumeStepFixture, _ int) (ResumeDecision, error) {
			d := f.in.Decision
			d.Handoff = &HandoffProof{Label: automationStoppedLabel}
			return d, nil
		}, ResumeStepDrift},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeStepFixture(t)
			f.authorize = func(n int) (ResumeDecision, error) { return tc.authorize(f, n) }
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, tc.reason)
			if f.auths != 1 || f.coder.calls() != 0 || len(f.cp.started) != 0 {
				t.Errorf("authorizations=%d coder calls=%d started=%d", f.auths, f.coder.calls(), len(f.cp.started))
			}
			f.assertGone(f.wtPath())
		})
	}
}

func TestResumeStepCheckpointFailsClosed(t *testing.T) {
	t.Run("intent not saved", func(t *testing.T) {
		f := newResumeStepFixture(t)
		f.cp.startErr = errors.New("disk full")
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckpoint)
		if f.coder.calls() != 0 || f.auths != 1 {
			t.Errorf("coder calls=%d", f.coder.calls())
		}
		f.assertGone(f.wtPath())
	})
	t.Run("result not saved", func(t *testing.T) {
		f := newResumeStepFixture(t)
		f.in.Decision = f.reviewDecision(f.head)
		f.reviewer.results = []*runner.ReviewResult{approve()}
		f.cp.doneErr = errors.New("disk full")
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
		if res.Review != nil {
			t.Error("an unsaved verdict is reported")
		}
	})
	t.Run("fix not saved", func(t *testing.T) {
		f := newResumeStepFixture(t)
		f.cp.doneErr = errors.New("disk full")
		f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			commitFix(t, dir, "fix.txt")
			return fixSuccess()
		})
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepCheckpoint)
		// The commit stays under a ref for diagnostics, never as a usable step.
		if res.PreservedRef == "" {
			t.Error("the fix commit is not preserved")
		}
	})
}

func TestResumeStepAuthorizationLostAfterTheFix(t *testing.T) {
	f := newResumeStepFixture(t)
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	f.authorize = func(n int) (ResumeDecision, error) {
		if n <= 2 { // the start and the first dispatch
			return f.in.Decision, nil
		}
		return ResumeDecision{}, &ResumeRefusal{Code: ResumeRefusedHumanHold, Detail: "needs-human-review label is present"}
	}
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepRefused, ResumeStepUnauthorized)
	if len(f.cp.done) != 0 || res.PreservedRef == "" || res.FixSHA == "" {
		t.Errorf("done=%d ref=%q fix=%q; want the commit saved for diagnostics and no result", len(f.cp.done), res.PreservedRef, res.FixSHA)
	}
	f.assertNothingPublished()
}

func TestResumeStepRefusesStaleOrForeignLocalState(t *testing.T) {
	t.Run("remote head moved", func(t *testing.T) {
		f := newResumeStepFixture(t)
		moved := f.pushOther("person.txt", "by hand\n")
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
		if !errors.Is(res.Err, git.ErrStaleHead) || f.coder.calls() != 0 {
			t.Errorf("err = %v, coder calls = %d", res.Err, f.coder.calls())
		}
		if f.remoteHead() != moved {
			t.Error("the person's commit was touched")
		}
	})
	t.Run("local branch ahead of origin", func(t *testing.T) {
		f := newResumeStepFixture(t)
		gitFixture(t, f.clone, "branch", "-q", rsBranch, "origin/"+rsBranch)
		gitFixture(t, f.clone, "checkout", "-q", rsBranch)
		commitFix(t, f.clone, "local.txt")
		local := gitFixture(t, f.clone, "rev-parse", "HEAD")
		gitFixture(t, f.clone, "checkout", "-q", "main")
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
		if !errors.Is(res.Err, git.ErrBranchDiverged) || f.coder.calls() != 0 {
			t.Errorf("err = %v, coder calls = %d", res.Err, f.coder.calls())
		}
		if got := gitFixture(t, f.clone, "rev-parse", rsBranch); got != local {
			t.Errorf("local unpublished work moved to %s", got)
		}
	})
	t.Run("branch checked out elsewhere", func(t *testing.T) {
		f := newResumeStepFixture(t)
		gitFixture(t, f.clone, "checkout", "-q", "-b", rsBranch, "origin/"+rsBranch)
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
		if f.coder.calls() != 0 {
			t.Error("the coder ran on a branch that is checked out elsewhere")
		}
		if got := gitFixture(t, f.clone, "branch", "--show-current"); got != rsBranch {
			t.Errorf("the other checkout was moved to %q", got)
		}
	})
}

func TestResumeStepRejectsInvalidInput(t *testing.T) {
	for name, edit := range map[string]func(f *resumeStepFixture){
		"publish action":   func(f *resumeStepFixture) { f.in.Decision.Action = ResumeActionPublishReview },
		"push action":      func(f *resumeStepFixture) { f.in.Decision.Action = ResumeActionPushFix },
		"promote action":   func(f *resumeStepFixture) { f.in.Decision.Action = ResumeActionPromote },
		"short head":       func(f *resumeStepFixture) { f.in.Decision.HeadSHA = "abc123" },
		"no authorization": func(f *resumeStepFixture) { f.in.Authorize = nil },
		"no checkpoint":    func(f *resumeStepFixture) { f.in.Checkpoint = nil },
		"other repository": func(f *resumeStepFixture) { f.in.PRURL = "https://github.com/x/y/pull/116" },
		"not a PR URL":     func(f *resumeStepFixture) { f.in.PRURL = "https://github.com/o/r/issues/116" },
		"protected branch": func(f *resumeStepFixture) { f.in.Branch = "main" },
		"no issue":         func(f *resumeStepFixture) { f.in.Issue = nil },
		"fix without findings": func(f *resumeStepFixture) {
			f.in.Decision.Review = nil
		},
		"fix of an approval": func(f *resumeStepFixture) { f.in.Decision.Review.Verdict = runner.VerdictApprove },
		"fix with a commit":  func(f *resumeStepFixture) { f.in.Decision.FixSHA = strings.Repeat("b", 40) },
		"no round after the fix": func(f *resumeStepFixture) {
			f.in.Decision.Round, f.in.Decision.MaxRounds = 3, 3
		},
		"round beyond the budget": func(f *resumeStepFixture) {
			f.in.Decision = f.reviewDecision(f.head)
			f.in.Decision.Round = 4
		},
		"review without a reviewer": func(f *resumeStepFixture) {
			f.in.Decision = f.reviewDecision(f.head)
			f.step.Config.Reviewer = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeStepFixture(t)
			edit(f)
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, ResumeStepInvalid)
			if f.auths != 0 || f.coder.calls() != 0 || len(f.cp.started) != 0 {
				t.Errorf("authorizations=%d coder calls=%d started=%d", f.auths, f.coder.calls(), len(f.cp.started))
			}
		})
	}
}

func TestSameResumeStep(t *testing.T) {
	base := func() ResumeDecision {
		return ResumeDecision{
			Action: ResumeActionFix, Round: 1, MaxRounds: 3, RecordedMax: 3, HeadSHA: strings.Repeat("a", 40), Legacy: true,
			Provider: "codex", Model: "m1",
			Review:  &runner.ReviewResult{Verdict: runner.VerdictRequestChanges, Summary: "s", Comments: []runner.ReviewComment{{File: "a.go", Line: 1, Comment: "c"}}},
			Handoff: &HandoffProof{Label: automationStoppedLabel, Round: 1, EscalationCommentID: "IC_1", LabelEventID: "LE_1", Legacy: &LegacyReview{Round: 1}},
		}
	}
	if !sameResumeStep(base(), base()) {
		t.Fatal("equal steps differ")
	}
	upper := base()
	upper.HeadSHA = strings.ToUpper(upper.HeadSHA)
	if !sameResumeStep(base(), upper) {
		t.Error("the case of the head matters")
	}
	for name, edit := range map[string]func(d *ResumeDecision){
		"action":       func(d *ResumeDecision) { d.Action = ResumeActionReview },
		"round":        func(d *ResumeDecision) { d.Round = 2 },
		"budget":       func(d *ResumeDecision) { d.MaxRounds = 2 },
		"recorded":     func(d *ResumeDecision) { d.RecordedMax = 2 },
		"head":         func(d *ResumeDecision) { d.HeadSHA = strings.Repeat("b", 40) },
		"fix":          func(d *ResumeDecision) { d.FixSHA = strings.Repeat("c", 40) },
		"provider":     func(d *ResumeDecision) { d.Provider = "claude" },
		"model":        func(d *ResumeDecision) { d.Model = "m2" },
		"legacy":       func(d *ResumeDecision) { d.Legacy = false },
		"finding":      func(d *ResumeDecision) { d.Review.Comments[0].Comment = "other" },
		"summary":      func(d *ResumeDecision) { d.Review.Summary = "other" },
		"no review":    func(d *ResumeDecision) { d.Review = nil },
		"no handoff":   func(d *ResumeDecision) { d.Handoff = nil },
		"label event":  func(d *ResumeDecision) { d.Handoff.LabelEventID = "LE_2" },
		"escalation":   func(d *ResumeDecision) { d.Handoff.EscalationCommentID = "IC_2" },
		"handoff head": func(d *ResumeDecision) { d.Handoff.HeadSHA = strings.Repeat("d", 40) },
	} {
		d := base()
		edit(&d)
		if sameResumeStep(base(), d) || sameResumeStep(d, base()) {
			t.Errorf("a changed %s is the same step", name)
		}
	}
}

// TestIssueWorkerResumeStepUsesTheRealGate checks the production wiring: the
// Developer and the reviewer go through the worker's quota gate, and only a
// continuous gate waits for a pause.
func TestIssueWorkerResumeStepUsesTheRealGate(t *testing.T) {
	cfg := &config.Config{
		Repo: "o/r", Coder: config.AgentConfig{Provider: "claude"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex"}},
	}
	continuous := &issueWorker{cfg: cfg, repoRoot: t.TempDir(), logDir: t.TempDir(), slots: 1, gate: newProviderGate(nil, nil, false, "claude", discardLogger())}
	s := continuous.resumeStep(discardLogger())
	if s.WaitProvider == nil || s.CoderProvider != "claude" || s.Config != cfg || s.Worktrees != continuous.wm {
		t.Errorf("continuous step = %+v", s)
	}
	if _, ok := s.NewCoder(1).(gatedCoder); !ok {
		t.Errorf("coder %T is not gated", s.NewCoder(1))
	}
	if _, ok := s.NewReviewer(2).(gatedReviewer); !ok {
		t.Errorf("reviewer %T is not gated", s.NewReviewer(2))
	}

	once := &issueWorker{cfg: cfg, repoRoot: t.TempDir(), gate: newProviderGate(nil, nil, true, "claude", discardLogger())}
	if once.resumeStep(discardLogger()).WaitProvider != nil {
		t.Error("a --once gate waits for a pause")
	}
	cfg2 := &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude"}}
	if (&issueWorker{cfg: cfg2}).resumeStep(discardLogger()).NewReviewer != nil {
		t.Error("a reviewer exists without a configured reviewer")
	}
}

// TestResumeStepRetainsWhenAWriterMayStillRun checks that a harness end that
// does not prove its processes stopped never retries, reads or removes the
// checkout, and that Close keeps it too.
func TestResumeStepRetainsWhenAWriterMayStillRun(t *testing.T) {
	for name, tc := range map[string]struct {
		err     error
		outcome ResumeStepOutcome
		reason  ResumeStepReason
	}{
		"timeout":        {context.DeadlineExceeded, ResumeStepFailed, ResumeStepHarness},
		"crash":          {errors.New("claude exited after 2s"), ResumeStepFailed, ResumeStepHarness},
		"abandoned pipe": {fmt.Errorf("claude exited: %w", exec.ErrWaitDelay), ResumeStepFailed, ResumeStepHarness},
		"quota with a child holding the pipes": {
			&runner.QuotaError{Provider: "claude", Role: "coder", Reason: runner.QuotaReasonUsageLimit, Unreaped: true},
			ResumeStepFailed, ResumeStepHarness,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeStepFixture(t)
			f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
				commitFix(t, dir, "fix.txt")
				return nil, tc.err
			})
			res := f.run(context.Background())
			wantOutcome(t, res, tc.outcome, tc.reason)
			if res.Retained == nil || res.Retained.Path != f.wtPath() || res.Retained.Unproven {
				t.Fatalf("retained = %v", res.Retained)
			}
			if f.coder.calls() != 1 || f.waits != 0 || f.auths != 2 || len(f.cp.done) != 0 {
				t.Errorf("calls=%d waits=%d authorizations=%d done=%d; want no retry, wait or revalidation", f.coder.calls(), f.waits, f.auths, len(f.cp.done))
			}
			if res.FixSHA != "" {
				t.Errorf("a fix was reported: %q", res.FixSHA)
			}
			if err := f.wm.Close(); !errors.Is(err, git.ErrWorktreeRetained) {
				t.Errorf("Close = %v, want retention", err)
			}
			if got := gitFixture(t, f.wtPath(), "log", "-1", "--format=%s"); got != "fix fix.txt" {
				t.Errorf("the checkout was touched: %q", got)
			}
			// Nothing replaces it, so a new attempt is refused too.
			wantOutcome(t, f.run(context.Background()), ResumeStepRefused, ResumeStepCheckout)
		})
	}
	t.Run("a reviewer is treated the same", func(t *testing.T) {
		f := newResumeStepFixture(t)
		f.in.Decision = f.reviewDecision(f.head)
		f.reviewer.errs = []error{context.DeadlineExceeded}
		f.reviewer.results = []*runner.ReviewResult{nil}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepHarness)
		if res.Retained == nil || f.reviewer.calls != 1 {
			t.Errorf("retained=%v calls=%d", res.Retained, f.reviewer.calls)
		}
	})
}

// TestResumeStepFixSavesTheExactCommitAfterAnAmend checks that the ref reported
// for the fix is the fix commit itself, not the last commit Release saw in the
// reflog of the checkout (here the commit before the amend).
func TestResumeStepFixSavesTheExactCommitAfterAnAmend(t *testing.T) {
	f := newResumeStepFixture(t)
	var first string
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, "fix.txt")
		first = gitFixture(t, dir, "rev-parse", "HEAD")
		writeFixture(t, dir, "more.txt", "more\n")
		gitFixture(t, dir, "add", "-A")
		gitFixture(t, dir, "commit", "-q", "--amend", "-m", "fix amended")
		return fixSuccess()
	})
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepDone, "")
	if res.FixSHA == first {
		t.Fatal("the amend did not change the commit")
	}
	if got := gitFixture(t, f.clone, "rev-parse", res.PreservedRef+"^{commit}"); got != res.FixSHA {
		t.Errorf("ref %s = %s, want the amended commit %s", res.PreservedRef, got, res.FixSHA)
	}
	f.assertGone(f.wtPath())
}

// TestResumeStepIgnoresStatusConfigurationAndKeepsAmbiguousWork checks that the
// cleanliness check does not depend on git configuration, and that a checkout
// that holds files the host cannot prove safe is never finished or saved.
func TestResumeStepIgnoresStatusConfigurationAndKeepsAmbiguousWork(t *testing.T) {
	for name, tc := range map[string]struct {
		config bool
		work   func(t *testing.T, dir string)
	}{
		"untracked source hidden by status.showUntrackedFiles=no": {true, func(t *testing.T, dir string) {
			writeFixture(t, dir, "hidden.go", "package hidden\n")
		}},
		"normal ignored file": {false, func(t *testing.T, dir string) {
			writeFixture(t, dir, ".gitignore", "*.out\n")
			commitFix(t, dir, "fix.txt")
			writeFixture(t, dir, "build.out", "binary\n")
		}},
	} {
		for _, action := range []ResumeAction{ResumeActionFix, ResumeActionReview} {
			t.Run(name+"/"+string(action), func(t *testing.T) {
				f := newResumeStepFixture(t)
				if tc.config {
					gitFixture(t, f.clone, "config", "status.showUntrackedFiles", "no")
				}
				leave := func(dir string) {
					tc.work(t, dir)
				}
				if action == ResumeActionFix {
					f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
						if !strings.Contains(name, "ignored") {
							commitFix(t, dir, "fix.txt")
						}
						leave(dir)
						return fixSuccess()
					})
				} else {
					f.in.Decision = f.reviewDecision(f.head)
					f.reviewer.results = []*runner.ReviewResult{approve()}
					f.reviewer.onCall = func() { leave(f.wtPath()) }
				}
				res := f.run(context.Background())
				wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
				if res.Retained == nil || res.Retained.Path != f.wtPath() || len(f.cp.done) != 0 || res.Review != nil {
					t.Fatalf("retained=%v done=%d review=%v; the ambiguous checkout must be kept and unreported", res.Retained, len(f.cp.done), res.Review)
				}
				if _, err := os.Stat(filepath.Join(f.wtPath(), map[bool]string{true: "hidden.go", false: "build.out"}[tc.config])); err != nil {
					t.Errorf("the file was lost: %v", err)
				}
			})
		}
	}
}

// TestResumeStepReviewRetryNeedsTheExactCleanHead checks that only a fix may
// continue from partial work: a review that is interrupted again by a quota
// needs the exact authorized head and a clean tree before it is repeated.
func TestResumeStepReviewRetryNeedsTheExactCleanHead(t *testing.T) {
	for name, dirty := range map[string]func(t *testing.T, dir string){
		"a descendant commit": func(t *testing.T, dir string) { commitFix(t, dir, "sneaky.txt") },
		"an untracked file":   func(t *testing.T, dir string) { writeFixture(t, dir, "partial.txt", "half\n") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeStepFixture(t)
			f.in.Decision = f.reviewDecision(f.head)
			f.reviewer.errs = []error{quotaErr(time.Time{}), nil}
			f.reviewer.results = []*runner.ReviewResult{nil, approve()}
			f.reviewer.onCall = func() {
				if f.reviewer.calls == 1 {
					dirty(t, f.wtPath())
				}
			}
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
			// Dirty work stays in the checkout; a clean descendant commit is
			// saved under a ref when the checkout is released.
			if f.reviewer.calls != 1 || res.Retained == nil && res.PreservedRef == "" || len(f.cp.done) != 0 {
				t.Errorf("reviewer calls=%d retained=%v ref=%q done=%d", f.reviewer.calls, res.Retained, res.PreservedRef, len(f.cp.done))
			}
		})
	}
}

// TestResumeStepCancellationWhileSavingTheFixRef checks that a cancellation
// during a read of the fix ref still reports the commit and its ref and ends
// canceled, not failed, and that the ref survives it.
func TestResumeStepCancellationWhileSavingTheFixRef(t *testing.T) {
	for _, nth := range []int{1, 2} {
		t.Run(fmt.Sprintf("read %d", nth), func(t *testing.T) {
			f := newResumeStepFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			reads := 0
			f.step.Git = func(c context.Context, dir string, args ...string) (string, error) {
				if len(args) > 0 && args[0] == "rev-parse" && strings.HasPrefix(args[len(args)-1], preservedRefPrefix) {
					if reads++; reads == nth {
						cancel()
					}
				}
				return githubOrigin(c, dir, args...)
			}
			f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
				commitFix(t, dir, "fix.txt")
				return fixSuccess()
			})
			res := f.run(ctx)
			wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
			if res.FixSHA == "" || res.PreservedRef == "" || len(f.cp.done) != 0 {
				t.Fatalf("fix=%q ref=%q done=%d", res.FixSHA, res.PreservedRef, len(f.cp.done))
			}
			if got := gitFixture(t, f.clone, "rev-parse", res.PreservedRef+"^{commit}"); got != res.FixSHA {
				t.Errorf("ref = %s, want %s", got, res.FixSHA)
			}
		})
	}
}

// TestResumeStepCancellationAfterTheHarnessAnswered checks that a cancellation
// right after a successful Developer or reviewer response, or during the reads
// that validate it, ends canceled, not failed, and that the checkout is still
// released: a clean commit is saved under a ref and the checkout removed.
func TestResumeStepCancellationAfterTheHarnessAnswered(t *testing.T) {
	cancelOn := func(f *resumeStepFixture, cancel context.CancelFunc, command string) {
		f.step.Git = func(c context.Context, dir string, args ...string) (string, error) {
			if len(args) > 0 && args[0] == command {
				cancel()
			}
			return githubOrigin(c, dir, args...)
		}
	}
	t.Run("fix answered then canceled", func(t *testing.T) {
		f := newResumeStepFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			commitFix(t, dir, "fix.txt")
			cancel()
			return fixSuccess()
		})
		res := f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		if res.PreservedRef == "" || res.Retained != nil || len(f.cp.done) != 0 {
			t.Errorf("ref=%q retained=%v done=%d", res.PreservedRef, res.Retained, len(f.cp.done))
		}
		f.assertGone(f.wtPath())
	})
	t.Run("fix validation canceled", func(t *testing.T) {
		f := newResumeStepFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancelOn(f, cancel, "diff")
		f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			commitFix(t, dir, "fix.txt")
			return fixSuccess()
		})
		res := f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		// The unverified commit is not reported as the fix, but Release saved it.
		if res.FixSHA != "" || res.PreservedRef == "" || len(f.cp.done) != 0 {
			t.Errorf("fix=%q ref=%q done=%d", res.FixSHA, res.PreservedRef, len(f.cp.done))
		}
		f.assertGone(f.wtPath())
	})
	t.Run("review answered then canceled", func(t *testing.T) {
		f := newResumeStepFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.in.Decision = f.reviewDecision(f.head)
		f.reviewer.results = []*runner.ReviewResult{approve()}
		f.reviewer.onCall = cancel
		res := f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		if res.Review != nil || res.Retained != nil || len(f.cp.done) != 0 {
			t.Errorf("review=%v retained=%v done=%d", res.Review, res.Retained, len(f.cp.done))
		}
		f.assertGone(f.wtPath())
	})
	t.Run("review validation canceled", func(t *testing.T) {
		f := newResumeStepFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.in.Decision = f.reviewDecision(f.head)
		f.reviewer.results = []*runner.ReviewResult{approve()}
		statuses := 0
		f.step.Git = func(c context.Context, dir string, args ...string) (string, error) {
			// The first status is the start check; cancel on the one that
			// validates the answer.
			if len(args) > 0 && args[0] == "status" {
				if statuses++; statuses == 2 {
					cancel()
				}
			}
			return githubOrigin(c, dir, args...)
		}
		res := f.run(ctx)
		wantOutcome(t, res, ResumeStepCanceled, ResumeStepStopRequested)
		if res.Review != nil || len(f.cp.done) != 0 {
			t.Errorf("review=%v done=%d", res.Review, len(f.cp.done))
		}
		f.assertGone(f.wtPath())
	})
}

// TestResumeStepFailedExactRefStillReportsTheReleasedRef checks that when the
// exact ref of the fix commit cannot be saved, the step stays failed and the
// ref Release saved is reported as the only diagnostic.
func TestResumeStepFailedExactRefStillReportsTheReleasedRef(t *testing.T) {
	f := newResumeStepFixture(t)
	f.step.Git = func(c context.Context, dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "update-ref" {
			return "", errors.New("cannot lock ref")
		}
		return githubOrigin(c, dir, args...)
	}
	f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
		commitFix(t, dir, "fix.txt")
		return fixSuccess()
	})
	res := f.run(context.Background())
	wantOutcome(t, res, ResumeStepFailed, ResumeStepNotRetained)
	if res.FixSHA == "" || res.PreservedRef == "" || len(f.cp.done) != 0 {
		t.Fatalf("fix=%q ref=%q done=%d", res.FixSHA, res.PreservedRef, len(f.cp.done))
	}
	if strings.Contains(res.PreservedRef, "resume-fix-") {
		t.Errorf("the failed exact ref %q is reported", res.PreservedRef)
	}
	if got := gitFixture(t, f.clone, "rev-parse", res.PreservedRef+"^{commit}"); got != res.FixSHA {
		t.Errorf("the released ref points at %s, want %s", got, res.FixSHA)
	}
	f.assertGone(f.wtPath())
}
