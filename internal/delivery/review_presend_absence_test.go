package delivery

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// triggerCtx is a context that is canceled, after act ran, the first time its
// error is read while cond holds. It models a shutdown that arrives at one exact
// point of the review: the loop reads the error right before each external call.
type triggerCtx struct {
	context.Context
	cancel context.CancelFunc
	cond   func() bool
	act    func()
	once   sync.Once
}

func newTriggerCtx(cond func() bool, act func()) (*triggerCtx, context.CancelFunc) {
	inner, cancel := context.WithCancel(context.Background())
	return &triggerCtx{Context: inner, cancel: cancel, cond: cond, act: act}, cancel
}

func (c *triggerCtx) Err() error {
	if c.Context.Err() == nil && c.cond() {
		c.once.Do(func() {
			if c.act != nil {
				c.act()
			}
			c.cancel()
		})
	}
	return c.Context.Err()
}

// commentIntentSaved reports whether the stored record holds the intent of the
// review comment of round 1 as a pending effect.
func commentIntentSaved(rl *recordedLoop) func() bool {
	return func() bool {
		rec, err := rl.recs.Load(9)
		if err != nil {
			return false
		}
		for _, e := range rec.Effects {
			if e.Kind == store.ReviewEffectComment && e.State == store.ReviewEffectPending {
				return true
			}
		}
		return false
	}
}

// TestDecideResumeAfterAShutdownBeforeTheCommentCall: the run saved the
// validated verdict and the intent of its review comment and was told to stop
// before it called the external write. The writer then proves the comment
// absent, so a later owner publishes the stored review once. This is the only
// path that saves an absent comment effect.
func TestDecideResumeAfterAShutdownBeforeTheCommentCall(t *testing.T) {
	a := publishedSHA(0)
	for _, tc := range []struct {
		res  *runner.ReviewResult
		want ResumeAction
	}{{requestChanges(), ResumeActionPublishReview}, {approve(), ResumeActionPublishReview}} {
		t.Run(tc.res.Verdict, func(t *testing.T) {
			rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{tc.res}}, successCoder())
			ctx, cancel := newTriggerCtx(commentIntentSaved(rl), nil)
			defer cancel()

			if got := rl.run(ctx); got != reviewCanceled {
				t.Fatalf("outcome = %v, want canceled", got)
			}
			if len(w.posts) != 0 || w.gh.readies != 0 || len(w.gh.labels) != 0 || w.evidenceReads != 0 || w.historyReads != 0 || rl.warnings() != 0 {
				t.Errorf("posts = %d readies = %d labels = %v reads = %d/%d warnings = %d; want no call after the shutdown",
					len(w.posts), w.gh.readies, w.gh.labels, w.evidenceReads, w.historyReads, rl.warnings())
			}
			rec := rl.load(t)
			wantEffects(t, "after the shutdown", rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectAbsent, ""))
			wantCoverage(t, "after the shutdown", rec, store.ReviewCoverageIntentsV1)
			if rec.Phase != store.ReviewPhaseVerdict || rec.Verdict == nil || rec.Verdict.Verdict != tc.res.Verdict {
				t.Fatalf("record = %+v, want the stored verdict", rec)
			}
			wantDecision(t, loopResume(t, rl, w, ""), step(tc.want, 1, 3, a, ""))
		})
	}
}

// TestShutdownBeforeTheCommentCallProvesNothingElse: the proof of absence needs
// the empty history of a comment and holds only for the review comment.
func TestShutdownBeforeTheCommentCallProvesNothingElse(t *testing.T) {
	t.Run("a copy of the review without its marker refuses", func(t *testing.T) {
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
		ctx, cancel := newTriggerCtx(commentIntentSaved(rl), nil)
		defer cancel()
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		w.add(w.viewer, visibleReview(1, 3, 0, requestChanges()))
		wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, "without its marker")
	})
	t.Run("an edited comment of the account refuses", func(t *testing.T) {
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder())
		ctx, cancel := newTriggerCtx(commentIntentSaved(rl), nil)
		defer cancel()
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		w.add(w.viewer, "unrelated note")
		w.comments[0].Edited = true
		wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, "edited")
	})
	t.Run("the escalation comment is never proven absent", func(t *testing.T) {
		rl, w := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
		escalationIntent := func() bool {
			rec, err := rl.recs.Load(9)
			if err != nil {
				return false
			}
			for _, e := range rec.Effects {
				if e.Kind == store.ReviewEffectComment && e.State == store.ReviewEffectPending && strings.Contains(e.Key, string(ReviewMarkerEscalation)) {
					return true
				}
			}
			return false
		}
		ctx, cancel := newTriggerCtx(escalationIntent, nil)
		defer cancel()
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		pending := 0
		for _, e := range rl.load(t).Effects {
			if strings.Contains(e.Key, string(ReviewMarkerEscalation)) {
				if e.State != store.ReviewEffectPending {
					t.Errorf("escalation comment effect = %+v, want it pending", e)
				}
				pending++
			}
		}
		if pending != 1 || len(w.posts) != 2 {
			t.Errorf("escalation effects = %d, posts = %d; want one pending effect and the call made", pending, len(w.posts))
		}
	})
}

// TestAmbiguousCommentWritesNeverProveAbsence: once the call was made, no outcome
// is a proof of absence. A canceled call that did not land, a failed call and a
// call whose response was lost all leave the intent pending, and the decision
// refuses to post again or follows the comment that the history shows.
func TestAmbiguousCommentWritesNeverProveAbsence(t *testing.T) {
	a := publishedSHA(0)
	t.Run("canceled during the call, not landed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
		w.onPost = func(*commentWorld, int, string) (bool, error) { cancel(); return false, context.Canceled }
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		wantEffects(t, "after the call", rl.load(t), commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
		wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, "in flight")
	})
	t.Run("canceled right after the call, landed", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
		w.onPost = func(*commentWorld, int, string) (bool, error) { cancel(); return true, nil }
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		wantEffects(t, "after the call", rl.load(t), commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
		wantDecision(t, loopResume(t, rl, w, ""), step(ResumeActionFix, 1, 3, a, ""))
	})
	t.Run("failed call that did not land", func(t *testing.T) {
		rl, w := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
		w.onPost = func(*commentWorld, int, string) (bool, error) {
			return false, errors.New("gh pr comment: connection reset")
		}
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v: a failed post must not change how the review ends", got)
		}
		wantEffects(t, "after the call", rl.load(t), commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
	})
}

// TestShutdownBeforeTheCommentCallSurvivesStoreFailures: a record that cannot be
// saved never reads as proof, and a failing store never changes the review.
func TestShutdownBeforeTheCommentCallSurvivesStoreFailures(t *testing.T) {
	t.Run("the absent mark and the lapse cannot be saved", func(t *testing.T) {
		root := t.TempDir()
		rl, w := newMarkedLoopAt(t, root, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), &fakeGH{})
		ctx, cancel := newTriggerCtx(commentIntentSaved(rl), func() {
			if err := rl.lock.Release(); err != nil {
				t.Error(err)
			}
		})
		defer cancel()

		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled: storage must not change the result", got)
		}
		if len(w.posts) != 0 || w.gh.readies != 0 {
			t.Errorf("posts = %d readies = %d; want no call after the shutdown", len(w.posts), w.gh.readies)
		}
		if rl.warnings() != 1 || !strings.Contains(logText(rl.logs), "the repository ownership lock is no longer held") {
			t.Errorf("warnings = %d:\n%s", rl.warnings(), logText(rl.logs))
		}
		// The store refused both saves, so the next owner reads the intent as it
		// was saved: pending, with the claim intact. That is no proof.
		rec := loadRecord(t, restart(t, rl, root), 9)
		wantEffects(t, "after the failed saves", rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
		wantCoverage(t, "after the failed saves", rec, store.ReviewCoverageIntentsV1)
		in := loopResume(t, rl, w, "")
		in.Record, in.RecordErr = rec, nil
		wantRefusal(t, in, ResumeRefusedUnsettled, "in flight")
	})
	t.Run("the intent and the lapse cannot be saved", func(t *testing.T) {
		root := t.TempDir()
		rl, w := newMarkedLoopAt(t, root, 3, &fakeReviewer{}, successCoder(), &fakeGH{})
		rl.checkpoint.roundStarted(1, 3, publishedSHA(0))
		rl.checkpoint.verdictReached(1, 3, publishedSHA(0), "claude", "opus", approve())
		if err := rl.lock.Release(); err != nil {
			t.Fatal(err)
		}
		// The shutdown has already arrived. The intent cannot be saved, so
		// nothing can mark the comment absent, and the post that the caller still
		// makes is unrecorded.
		w.onPost = func(*commentWorld, int, string) (bool, error) { return false, context.Canceled }
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = rl.postComment(ctx, ReviewMarkerReview, 1, formatReviewComment(1, 3, "claude", "opus", publishedSHA(0), approve().Verdict, approve().Summary, approve().Comments))
		if len(w.posts) != 1 {
			t.Fatalf("posts = %d; without a saved intent the caller's post goes ahead unrecorded", len(w.posts))
		}
		if len(rl.checkpoint.rec.Effects) != 0 || !rl.checkpoint.disabled {
			t.Fatalf("checkpoint = %+v, want the verdict without any effect and no further record", rl.checkpoint.rec)
		}
		rec := loadRecord(t, restart(t, rl, root), 9)
		wantCoverage(t, "after the failed saves", rec, store.ReviewCoverageIntentsV1)
		wantEffects(t, "after the failed saves", rec)
		in := loopResume(t, rl, w, "")
		in.Record, in.RecordErr = rec, nil
		wantRefusal(t, in, ResumeRefusedUnsettled, "not recorded and its marker is absent")
	})
}
