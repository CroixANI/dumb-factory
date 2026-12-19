package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// fixPauseEnv drives a review loop whose review requests changes in round 1
// and whose fix coder is scripted per call. The fix writes its partial edits
// to a file in the shared worktree so tests can see whether anything
// discarded them, and local checkout verification fails while they exist,
// like git.VerifyCheckout on a dirty tree.
type fixPauseEnv struct {
	loop    *reviewLoop
	rev     *fakeReviewer
	gh      *fakeGH
	coder   *scriptedCoder
	partial string
	// human, when set, is the head a person pushed to the PR.
	human atomic.Value
	waits int
}

func newFixPauseEnv(t *testing.T, step func(e *fixPauseEnv, n int) (*runner.CoderResult, error)) *fixPauseEnv {
	t.Helper()
	e := &fixPauseEnv{rev: &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}, gh: &fakeGH{}}
	e.loop = newTestLoop(t, 3, e.rev, nil, e.gh)
	e.partial = filepath.Join(e.loop.workDir, "partial.go")
	e.coder = &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) { return step(e, n) }}
	e.loop.newCoder = func(int) runner.Coder { return e.coder }
	e.gh.headFn = func(int) (string, error) {
		if _, err := os.Stat(e.partial); err == nil {
			return "", errors.New("working tree has uncommitted changes")
		}
		return e.gh.publishedHead(), nil
	}
	enablePause(e.loop, &pausedPR{snap: func(int) (github.PRSnapshot, error) {
		if h, _ := e.human.Load().(string); h != "" {
			return draftSnapshot(h), nil
		}
		return draftSnapshot(e.gh.publishedHead()), nil
	}})
	e.loop.waitProvider = func(ctx context.Context, _ string) error {
		e.waits++
		return ctx.Err()
	}
	return e
}

// interrupted leaves partial edits in the worktree and reports a quota.
func (e *fixPauseEnv) interrupted(t *testing.T) (*runner.CoderResult, error) {
	t.Helper()
	if err := os.WriteFile(e.partial, []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return nil, quotaErr(time.Time{})
}

// retained asserts that the partial edits survived the pause.
func (e *fixPauseEnv) retained(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(e.partial); err != nil {
		t.Errorf("partial edits lost across the pause: %v", err)
	}
}

func fixDone() (*runner.CoderResult, error) {
	return &runner.CoderResult{Status: "success", Branch: strPtr("feat/issue-7-x")}, nil
}

// TestReviewLoopFixPauseRetainsEditsAndNeverRepeatsWrites checks the paused
// review fix: the partial edits stay in place and the clean-checkout check
// does not run on them during the pause, the round and the single review
// comment are kept, the fix is pushed exactly once, and a PR change at
// either revalidation point or before the push stops every further write.
func TestReviewLoopFixPauseRetainsEditsAndNeverRepeatsWrites(t *testing.T) {
	humanHead := strings.Repeat("f", 40)

	t.Run("resumes in the same round", func(t *testing.T) {
		e := newFixPauseEnv(t, func(e *fixPauseEnv, n int) (*runner.CoderResult, error) {
			if n == 1 {
				return e.interrupted(t)
			}
			e.retained(t)
			if err := os.Remove(e.partial); err != nil { // the resumed coder commits them
				t.Error(err)
			}
			return fixDone()
		})
		if got := e.loop.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v (%s), want approved", got, e.loop.escalation)
		}
		if e.coder.calls() != 2 || len(e.gh.pushes) != 1 || e.waits != 1 {
			t.Fatalf("fix calls=%d pushes=%v waits=%d; want 2, one push, one wait", e.coder.calls(), e.gh.pushes, e.waits)
		}
		if len(e.gh.comments) != 2 || !strings.Contains(e.gh.comments[0], "round 1/3") || !strings.Contains(e.gh.comments[1], "round 2/3") {
			t.Fatalf("comments = %q; want rounds 1/3 and 2/3 once each", e.gh.comments)
		}
	})

	t.Run("head changes during a second pause", func(t *testing.T) {
		e := newFixPauseEnv(t, func(e *fixPauseEnv, n int) (*runner.CoderResult, error) {
			switch n {
			case 1:
				return e.interrupted(t)
			case 2: // another slot's quota failure keeps the provider paused
				e.retained(t)
				return nil, skipped("claude", nil)
			}
			t.Error("fix repeated after the PR head changed")
			return fixDone()
		})
		e.loop.waitProvider = func(ctx context.Context, _ string) error {
			if e.waits++; e.waits == 2 {
				e.human.Store(humanHead)
			}
			return ctx.Err()
		}
		if got := e.loop.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		e.retained(t)
		if e.loop.escalation != pauseHeadMoved || e.coder.calls() != 2 || e.waits != 2 {
			t.Fatalf("escalation=%q fix calls=%d waits=%d", e.loop.escalation, e.coder.calls(), e.waits)
		}
		if len(e.gh.pushes) != 0 || e.gh.readies != 0 || len(e.gh.labels) != 1 || e.rev.calls != 1 {
			t.Fatalf("pushes=%v readies=%d labels=%v reviews=%d", e.gh.pushes, e.gh.readies, e.gh.labels, e.rev.calls)
		}
		// One review comment and one escalation note: nothing repeated.
		if len(e.gh.comments) != 2 || !strings.Contains(e.gh.comments[0], "**Verdict:**") || !strings.Contains(e.gh.comments[1], "paused for a provider usage limit") {
			t.Fatalf("comments = %q", e.gh.comments)
		}
	})

	t.Run("head changes while the resumed fix runs", func(t *testing.T) {
		e := newFixPauseEnv(t, func(e *fixPauseEnv, n int) (*runner.CoderResult, error) {
			if n == 1 {
				return e.interrupted(t)
			}
			e.retained(t)
			e.human.Store(humanHead) // a person pushes while the coder works
			return fixDone()
		})
		if got := e.loop.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		e.retained(t)
		if e.loop.escalation != headChanged || e.coder.calls() != 2 {
			t.Fatalf("escalation=%q fix calls=%d", e.loop.escalation, e.coder.calls())
		}
		if len(e.gh.pushes) != 0 || e.gh.readies != 0 || len(e.gh.labels) != 1 || len(e.gh.comments) != 2 {
			t.Fatalf("pushes=%v readies=%d labels=%v comments=%q", e.gh.pushes, e.gh.readies, e.gh.labels, e.gh.comments)
		}
	})
}

// TestReviewLoopFixResumeNoteOnlyAfterInterruption checks that a fix call
// skipped before it started is repeated with the original prompt, and that
// every attempt after a real interruption continues the retained work.
func TestReviewLoopFixResumeNoteOnlyAfterInterruption(t *testing.T) {
	e := newFixPauseEnv(t, func(e *fixPauseEnv, n int) (*runner.CoderResult, error) {
		switch n {
		case 1:
			return nil, skipped("claude", nil)
		case 2:
			return e.interrupted(t)
		case 3:
			return nil, skipped("claude", nil)
		}
		_ = os.Remove(e.partial)
		return fixDone()
	})
	if got := e.loop.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v (%s), want approved", got, e.loop.escalation)
	}
	const note = "Resuming after a provider quota pause"
	if len(e.coder.prompts) != 4 {
		t.Fatalf("fix calls = %d, want 4", len(e.coder.prompts))
	}
	for i, wantNote := range []bool{false, false, true, true} {
		if got := strings.Contains(e.coder.prompts[i], note); got != wantNote {
			t.Errorf("fix attempt %d has continuation note = %v, want %v", i+1, got, wantNote)
		}
	}
	if len(e.gh.pushes) != 1 || len(e.gh.comments) != 2 {
		t.Fatalf("pushes=%v comments=%q; want one push and one comment per round", e.gh.pushes, e.gh.comments)
	}
}

// TestReviewLoopWiringFollowsPauseMode checks how a worker builds its review
// loop: continuous mode waits for the shared pause on the coder's provider
// and gates both harness roles, while --once and a missing gate never wait.
func TestReviewLoopWiringFollowsPauseMode(t *testing.T) {
	cfg := &config.Config{
		Repo:     "o/r",
		Coder:    config.AgentConfig{Provider: "claude"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex"}, MaxRounds: 2},
	}
	for _, tc := range []struct {
		name  string
		gate  *providerGate
		waits bool
	}{
		{"continuous", newProviderGate(nil, nil, false, "claude", discardLogger()), true},
		{"once", newProviderGate(nil, nil, true, "claude", discardLogger()), false},
		{"no gate", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &issueWorker{cfg: cfg, logDir: "logs", logger: discardLogger(), gate: tc.gate}
			l := w.newReviewLoop(&github.Issue{Number: 5}, "p", "dir", "b", "url", discardLogger())
			if (l.waitProvider != nil) != tc.waits {
				t.Fatalf("waitProvider set = %v, want %v", l.waitProvider != nil, tc.waits)
			}
			if l.coderProvider != "claude" {
				t.Errorf("coderProvider = %q, want claude", l.coderProvider)
			}
			rev, coder := l.newReviewer(1), l.newCoder(1)
			if tc.gate == nil {
				if _, ok := rev.(*runner.SubprocessReviewer); !ok {
					t.Errorf("reviewer %T gated without a gate", rev)
				}
				if _, ok := coder.(*runner.SubprocessCoder); !ok {
					t.Errorf("coder %T gated without a gate", coder)
				}
				return
			}
			gr, ok := rev.(gatedReviewer)
			if !ok || gr.gate != tc.gate || gr.provider != "codex" {
				t.Errorf("reviewer = %#v, want gated codex reviewer", rev)
			}
			gc, ok := coder.(gatedCoder)
			if !ok || gc.gate != tc.gate || gc.provider != "claude" || gc.role != roleFix {
				t.Errorf("coder = %#v, want gated claude fix coder", coder)
			}
		})
	}
}
