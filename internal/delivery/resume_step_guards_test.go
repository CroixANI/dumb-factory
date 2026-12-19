package delivery

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
)

// hideEdit edits the tracked README.md in dir and hides the edit from
// `git status` the way a tool can: assume-unchanged or skip-worktree.
func hideEdit(t *testing.T, dir, flag string) {
	t.Helper()
	gitFixture(t, dir, "update-index", flag, "README.md")
	writeFixture(t, dir, "README.md", "hidden edit\n")
	if got := gitFixture(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("the edit is not hidden from status: %q", got)
	}
}

// TestResumeStepReauthorizesRightBeforeTheFirstDispatch checks that the
// authorization read before the intent, the fetch and the worktree is read
// again before the first harness call, for the fix and the review: a hold, a
// changed decision or an unreadable state that appears while the step prepares
// its checkout stops it before any harness runs, and the clean checkout is
// released.
func TestResumeStepReauthorizesRightBeforeTheFirstDispatch(t *testing.T) {
	for _, action := range []ResumeAction{ResumeActionFix, ResumeActionReview} {
		for name, tc := range map[string]struct {
			answer func(f *resumeStepFixture) (ResumeDecision, error)
			reason ResumeStepReason
		}{
			"a hold appeared": {func(*resumeStepFixture) (ResumeDecision, error) {
				return ResumeDecision{}, &ResumeRefusal{Code: ResumeRefusedHumanHold, Detail: "needs-human-review label is present"}
			}, ResumeStepUnauthorized},
			"the head moved": {func(f *resumeStepFixture) (ResumeDecision, error) {
				d := f.in.Decision
				d.HeadSHA = strings.Repeat("b", 40)
				return d, nil
			}, ResumeStepDrift},
			"the round changed": {func(f *resumeStepFixture) (ResumeDecision, error) {
				d := f.in.Decision
				d.Round++
				return d, nil
			}, ResumeStepDrift},
			"the state is unreadable": {func(*resumeStepFixture) (ResumeDecision, error) {
				return ResumeDecision{}, errors.New("gh is down")
			}, ResumeStepUnauthorized},
		} {
			t.Run(string(action)+"/"+name, func(t *testing.T) {
				f := newResumeStepFixture(t)
				if action == ResumeActionReview {
					f.in.Decision = f.reviewDecision(f.head)
					f.reviewer.errs, f.reviewer.results = []error{nil}, []*runner.ReviewResult{approve()}
				}
				changed := false
				f.cp.onStart = func() { changed = true }
				f.authorize = func(int) (ResumeDecision, error) {
					if changed {
						return tc.answer(f)
					}
					return f.in.Decision, nil
				}
				res := f.run(context.Background())
				wantOutcome(t, res, ResumeStepRefused, tc.reason)
				if f.coder.calls() != 0 || f.reviewer.calls != 0 || res.Calls != 0 || f.waits != 0 {
					t.Errorf("harness calls: coder=%d reviewer=%d step=%d waits=%d", f.coder.calls(), f.reviewer.calls, res.Calls, f.waits)
				}
				if len(f.cp.started) != 1 || len(f.cp.done) != 0 || f.auths != 2 || res.FixSHA != "" || res.Review != nil {
					t.Errorf("started=%d done=%d authorizations=%d fix=%q review=%v", len(f.cp.started), len(f.cp.done), f.auths, res.FixSHA, res.Review)
				}
				if res.Retained != nil {
					t.Errorf("a clean checkout was retained: %v", res.Retained)
				}
				f.assertGone(f.wtPath())
				f.assertNothingPublished()
			})
		}
	}
}

// TestResumeStepSeesHiddenTrackedEdits checks that an edit made invisible to
// `git status` by assume-unchanged or skip-worktree counts as work: before a
// review is repeated after a quota, in the verdict of a review and in the fix
// commit, as it does for Release. The checkout is kept with the edit in it.
func TestResumeStepSeesHiddenTrackedEdits(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run("review retry"+flag, func(t *testing.T) {
			f := newResumeStepFixture(t)
			f.in.Decision = f.reviewDecision(f.head)
			f.reviewer.errs = []error{quotaErr(time.Time{}), nil}
			f.reviewer.results = []*runner.ReviewResult{nil, approve()}
			f.reviewer.onCall = func() {
				if f.reviewer.calls == 1 {
					hideEdit(t, f.wtPath(), flag)
				}
			}
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepRefused, ResumeStepCheckout)
			if f.reviewer.calls != 1 || f.waits != 1 || len(f.cp.done) != 0 || res.Review != nil {
				t.Errorf("reviewer calls=%d waits=%d done=%d review=%v; want the repeat refused after the wait", f.reviewer.calls, f.waits, len(f.cp.done), res.Review)
			}
			if res.Retained == nil || res.Retained.Path != f.wtPath() {
				t.Fatalf("retained = %v", res.Retained)
			}
			if b, err := os.ReadFile(filepath.Join(f.wtPath(), "README.md")); err != nil || string(b) != "hidden edit\n" {
				t.Errorf("the hidden edit was lost: %q %v", b, err)
			}
		})

		t.Run("review verdict"+flag, func(t *testing.T) {
			f := newResumeStepFixture(t)
			f.in.Decision = f.reviewDecision(f.head)
			f.reviewer.errs, f.reviewer.results = []error{nil}, []*runner.ReviewResult{approve()}
			f.reviewer.onCall = func() { hideEdit(t, f.wtPath(), flag) }
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
			if res.Review != nil || res.Retained == nil || len(f.cp.done) != 0 {
				t.Errorf("review=%v retained=%v done=%d; the verdict of a reviewer that edited a file is void", res.Review, res.Retained, len(f.cp.done))
			}
		})

		t.Run("fix commit"+flag, func(t *testing.T) {
			f := newResumeStepFixture(t)
			f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
				commitFix(t, dir, "fix.txt")
				hideEdit(t, dir, flag)
				return fixSuccess()
			})
			res := f.run(context.Background())
			wantOutcome(t, res, ResumeStepFailed, ResumeStepBadResult)
			if res.FixSHA != "" || res.Retained == nil || len(f.cp.done) != 0 {
				t.Errorf("fix=%q retained=%v done=%d; a fix that leaves a hidden edit is no result", res.FixSHA, res.Retained, len(f.cp.done))
			}
		})
	}

	// A fix that was interrupted may still continue from its partial work.
	t.Run("a partial fix still continues", func(t *testing.T) {
		f := newResumeStepFixture(t)
		f.coderDoes(func(n int, _, dir string) (*runner.CoderResult, error) {
			if n == 1 {
				hideEdit(t, dir, "--assume-unchanged")
				writeFixture(t, dir, "partial.txt", "half\n")
				return nil, quotaErr(time.Time{})
			}
			gitFixture(t, dir, "update-index", "--no-assume-unchanged", "README.md")
			commitFix(t, dir, "fix.txt")
			return fixSuccess()
		})
		wantOutcome(t, f.run(context.Background()), ResumeStepDone, "")
		if f.coder.calls() != 2 {
			t.Errorf("coder calls = %d, want the fix repeated on its partial work", f.coder.calls())
		}
	})
}

// missingCoder is the real gated-free coder adapter for an executable that
// does not exist.
func missingCoder(t *testing.T) runner.Coder {
	t.Helper()
	return &runner.SubprocessCoder{
		Provider: "claude", Binary: filepath.Join(t.TempDir(), "missing-harness"),
		Logger: discardLogger(), SuppressStderr: true,
	}
}

// TestResumeStepProvenStartFailureReleasesTheCleanCheckout checks the real
// coder and reviewer adapters on an executable that cannot be started. The
// runner proves that no process existed, so nothing can write in the checkout:
// the step fails without a retry or a wait, the clean checkout is released and
// a later attempt starts afresh. Every other failure keeps it.
func TestResumeStepProvenStartFailureReleasesTheCleanCheckout(t *testing.T) {
	t.Run("fix", func(t *testing.T) {
		f := newResumeStepFixture(t)
		f.step.NewCoder = func(int) runner.Coder { return missingCoder(t) }
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepHarness)
		if !runner.IsNotStarted(res.Err) || res.Retained != nil || res.Calls != 1 || f.waits != 0 || len(f.cp.done) != 0 || f.auths != 2 {
			t.Fatalf("err=%v retained=%v calls=%d waits=%d done=%d authorizations=%d", res.Err, res.Retained, res.Calls, f.waits, len(f.cp.done), f.auths)
		}
		f.assertGone(f.wtPath())
		if err := f.wm.Close(); err != nil {
			t.Errorf("Close = %v, want nothing kept", err)
		}

		// The same pull request can be resumed again.
		f.step.NewCoder = func(int) runner.Coder { return f.coder }
		f.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			commitFix(t, dir, "fix.txt")
			return fixSuccess()
		})
		wantOutcome(t, f.run(context.Background()), ResumeStepDone, "")
	})

	t.Run("review", func(t *testing.T) {
		f := newResumeStepFixture(t)
		f.in.Decision = f.reviewDecision(f.head)
		f.step.NewReviewer = func(int) runner.Reviewer {
			return runner.NewSubprocessReviewer(config.AgentConfig{Provider: "claude", Binary: filepath.Join(t.TempDir(), "missing-harness")},
				runner.SubprocessOptions{Logger: discardLogger(), SuppressStderr: true})
		}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepHarness)
		if !runner.IsNotStarted(res.Err) || res.Retained != nil || res.Calls != 1 || f.waits != 0 || len(f.cp.done) != 0 {
			t.Fatalf("err=%v retained=%v calls=%d waits=%d done=%d", res.Err, res.Retained, res.Calls, f.waits, len(f.cp.done))
		}
		f.assertGone(f.wtPath())
	})

	t.Run("partial work of an earlier attempt stays", func(t *testing.T) {
		f := newResumeStepFixture(t)
		f.step.NewCoder = func(int) runner.Coder { return f.coder }
		f.coderDoes(func(n int, _, dir string) (*runner.CoderResult, error) {
			if n == 1 {
				writeFixture(t, dir, "partial.txt", "half\n")
				return nil, quotaErr(time.Time{})
			}
			return missingCoder(t).Run(context.Background(), "", dir)
		})
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepHarness)
		if res.Calls != 2 || f.waits != 1 || res.Retained == nil || res.Retained.Path != f.wtPath() {
			t.Fatalf("calls=%d waits=%d retained=%v; want the partial fix kept", res.Calls, f.waits, res.Retained)
		}
		if _, err := os.Stat(filepath.Join(f.wtPath(), "partial.txt")); err != nil {
			t.Errorf("partial edits lost: %v", err)
		}
	})

	t.Run("a process that started and failed keeps the checkout", func(t *testing.T) {
		if _, err := exec.LookPath("sh"); err != nil {
			t.Skip("needs a shell")
		}
		f := newResumeStepFixture(t)
		script := filepath.Join(t.TempDir(), "crash.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		f.step.NewCoder = func(int) runner.Coder {
			return &runner.SubprocessCoder{Provider: "claude", Binary: script, Logger: discardLogger(), SuppressStderr: true}
		}
		res := f.run(context.Background())
		wantOutcome(t, res, ResumeStepFailed, ResumeStepHarness)
		if runner.IsNotStarted(res.Err) || res.Retained == nil || res.Retained.Path != f.wtPath() {
			t.Fatalf("err=%v retained=%v; an exit proves nothing about its children", res.Err, res.Retained)
		}
		if err := f.wm.Close(); err == nil {
			t.Error("Close removed the retained checkout")
		}
	})
}
