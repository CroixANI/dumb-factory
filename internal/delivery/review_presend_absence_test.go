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
func commentIntentSaved(rl *recordedLoop) func() bool { return commentIntentSavedAt(rl, 1) }

// commentIntentSavedAt is commentIntentSaved for the review comment of round.
func commentIntentSavedAt(rl *recordedLoop, round int) func() bool {
	return func() bool {
		rec, err := rl.recs.Load(9)
		if err != nil || rec.Round != round {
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

// TestAbsentCommentOfTheLastRound: publishing needs no round after it, but
// findings that no fix can follow are not published, so the exhausted request
// for changes refuses with the rounds code and an approval still publishes.
func TestAbsentCommentOfTheLastRound(t *testing.T) {
	for _, tc := range []struct {
		res  *runner.ReviewResult
		want ResumeAction
	}{{requestChanges(), ""}, {approve(), ResumeActionPublishReview}} {
		t.Run(tc.res.Verdict, func(t *testing.T) {
			rl, w := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{tc.res}}, successCoder())
			ctx, cancel := newTriggerCtx(commentIntentSaved(rl), nil)
			defer cancel()
			if got := rl.run(ctx); got != reviewCanceled {
				t.Fatalf("outcome = %v", got)
			}
			in := loopResume(t, rl, w, "")
			in.ConfiguredMaxRounds = 1
			if tc.want == "" {
				wantRefusal(t, in, ResumeRefusedRounds, "no review round remains")
				return
			}
			wantDecision(t, in, step(tc.want, 1, 1, publishedSHA(0), ""))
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

// TestAbsentCommentIsNotPublishedBesideAnotherReviewOfTheAccount: the intent
// is proven absent for head A, but the pull request went to head B, was
// reviewed by the account there and came back to A. The history holds no
// creation time of the absent comment to order the two, and clocks and round
// numbers are no order either, so any review of the account for another head
// that the record does not prove older refuses, whatever its time or round.
func TestAbsentCommentIsNotPublishedBesideAnotherReviewOfTheAccount(t *testing.T) {
	a := publishedSHA(0)
	atA := func(t *testing.T, res *runner.ReviewResult) (*recordedLoop, *commentWorld) {
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{res}}, successCoder())
		ctx, cancel := newTriggerCtx(commentIntentSaved(rl), nil)
		defer cancel()
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		return rl, w
	}
	review := func(round int) string { return visibleReview(round, 3, 1, approve()) }
	for _, res := range []*runner.ReviewResult{requestChanges(), approve()} {
		for _, tc := range []struct {
			name string
			body func(t *testing.T) string
			edit bool
		}{
			{"marked review of B of the same round", func(t *testing.T) string {
				return markedVisible(t, review(1), roundMarker(ReviewMarkerReview, 1, 1))
			}, false},
			{"marked review of B of a later round", func(t *testing.T) string {
				return markedVisible(t, review(2), roundMarker(ReviewMarkerReview, 2, 1))
			}, false},
			{"plain review of B without a marker", func(*testing.T) string { return review(1) }, false},
			{"edited marked review of B of an earlier round", func(t *testing.T) string {
				return markedVisible(t, review(1), roundMarker(ReviewMarkerReview, 1, 1))
			}, true},
		} {
			for _, early := range []bool{false, true} {
				name := res.Verdict + "/" + tc.name + "/newer"
				if early {
					name = res.Verdict + "/" + tc.name + "/older"
				}
				t.Run(name, func(t *testing.T) {
					rl, w := atA(t, res)
					w.add(w.viewer, tc.body(t))
					c := &w.comments[len(w.comments)-1]
					c.Edited = tc.edit
					if early {
						c.CreatedAt = c.CreatedAt.AddDate(-1, 0, 0)
					}
					detail := "another head"
					if tc.edit {
						detail = "edited"
					}
					wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, detail)
				})
			}
		}
	}
	t.Run("a review of another account is not a review of the account", func(t *testing.T) {
		rl, w := atA(t, approve())
		w.add(mallory, markedVisible(t, review(1), roundMarker(ReviewMarkerReview, 1, 1)))
		wantDecision(t, loopResume(t, rl, w, ""), step(ResumeActionPublishReview, 1, 3, a, ""))
	})
}

// TestAbsentCommentRefusesReviewsOfEarlierRounds: the record is at round 2, so
// the reviews of round 1 are in the history. A marker names a round but binds
// nothing to this record, and the store drops the effects of earlier rounds, so
// a lower round proves nothing: a new marked review of round 1 for another head
// (A at round 2, then B reviewed anew, then back to A) looks the same as the
// genuine one. Both refuse; the genuine one is a conservative refusal.
func TestAbsentCommentRefusesReviewsOfEarlierRounds(t *testing.T) {
	run := func(t *testing.T) (*recordedLoop, *commentWorld) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
		rl, w := newMarkedLoop(t, 3, rev, successCoder())
		ctx, cancel := newTriggerCtx(commentIntentSavedAt(rl, 2), nil)
		defer cancel()
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v", got)
		}
		if rec := rl.load(t); rec.Round != 2 || len(w.posts) != 1 || len(rec.Effects) != 1 || rec.Effects[0].State != store.ReviewEffectAbsent {
			t.Fatalf("round = %d, posts = %d, effects = %+v; want the shutdown at round 2 after one post", rec.Round, len(w.posts), rec.Effects)
		}
		return rl, w
	}
	t.Run("the genuine marked review of round 1", func(t *testing.T) {
		rl, w := run(t)
		wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, "another head")
	})
	t.Run("a new marked review of round 1 for another head", func(t *testing.T) {
		rl, w := run(t)
		w.comments = w.comments[:0]
		w.add(w.viewer, markedVisible(t, visibleReview(1, 3, 2, requestChanges()), roundMarker(ReviewMarkerReview, 1, 2)))
		wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, "another head")
	})
	t.Run("without any review of the account it publishes", func(t *testing.T) {
		rl, w := run(t)
		w.comments = w.comments[:0]
		in := loopResume(t, rl, w, "")
		wantDecision(t, in, step(ResumeActionPublishReview, 2, 3, in.Candidate.Head, ""))
	})
}

// ordinaryRepairedApprovalBeforeComment produces the proven earlier
// review: the approval of the old head was posted and confirmed, a conflict
// repair pushed a new head, the round was repeated on it and a shutdown came
// before its comment. The record holds the confirmed comment and the confirmed
// repair chain to the current head, so the old review is older and the new one
// publishes. Anything the record does not prove still refuses.
func ordinaryRepairedApprovalBeforeComment(t *testing.T, summary string) (*recordedLoop, *commentWorld) {
	t.Helper()
	repaired := publishedSHA(1)
	first := approve()
	if summary != "" {
		first.Summary = summary
	}
	rev := &fakeReviewer{results: []*runner.ReviewResult{first, approve()}}
	h := newRepairHarness(t, 3, rev)
	h.use(h.r, func(call int, _ string) bool { return call == 2 })
	secondIntent := func() bool {
		rec, err := h.rl.recs.Load(9)
		return err == nil && rec.HeadSHA == repaired && rec.Phase == store.ReviewPhaseVerdict && commentIntentSavedAt(h.rl, 1)()
	}
	ctx, cancel := newTriggerCtx(secondIntent, nil)
	defer cancel()
	if got := h.rl.run(ctx); got != reviewCanceled {
		t.Fatalf("outcome = %v", got)
	}
	rec := h.rl.load(t)
	if len(h.w.posts) != 1 || len(rec.Effects) != 3 || rec.Effects[2].State != store.ReviewEffectAbsent || h.w.gh.readies != 0 {
		t.Fatalf("posts = %d, effects = %+v; want the old review, the repair and an absent new review", len(h.w.posts), rec.Effects)
	}
	return h.rl, h.w
}

func TestAbsentCommentAfterAConflictRepairOfTheSameRound(t *testing.T) {
	repaired := publishedSHA(1)
	run := func(t *testing.T) (*recordedLoop, *commentWorld) { return ordinaryRepairedApprovalBeforeComment(t, "") }
	t.Run("the record proves the old review older", func(t *testing.T) {
		rl, w := run(t)
		wantDecision(t, loopResume(t, rl, w, ""), step(ResumeActionPublishReview, 1, 3, repaired, ""))
	})
	t.Run("the old review's summary quotes the host title", func(t *testing.T) {
		// Reviewer text of any content is data: it must neither break the proof
		// of a genuine confirmed review nor be parsed as host structure.
		rl, w := ordinaryRepairedApprovalBeforeComment(t, "As in the ## Automated review — round 1/3 of an earlier pull request, the loop is unbounded.")
		if !strings.Contains(w.comments[0].Body, "## Automated review — round 1/3 of an earlier") {
			t.Fatalf("the old review does not hold the quoted title: %q", w.comments[0].Body)
		}
		wantDecision(t, loopResume(t, rl, w, ""), step(ResumeActionPublishReview, 1, 3, repaired, ""))
	})
	t.Run("a second review of the account for the old head", func(t *testing.T) {
		rl, w := run(t)
		w.add(w.viewer, markedVisible(t, visibleReview(1, 3, 0, approve()), roundMarker(ReviewMarkerReview, 1, 0)))
		wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, "another head")
	})
	t.Run("a review of the account for a third head", func(t *testing.T) {
		rl, w := run(t)
		w.add(w.viewer, markedVisible(t, visibleReview(1, 3, 2, approve()), roundMarker(ReviewMarkerReview, 1, 2)))
		wantRefusal(t, loopResume(t, rl, w, ""), ResumeRefusedUnsettled, "another head")
	})
	for _, tc := range []struct {
		name   string
		mutate func(in *ResumeInput)
		code   ResumeRefusalCode
		detail string
	}{
		{"the old review was reposted under another ID", func(in *ResumeInput) { in.History.Comments[0].ID = "IC_77" }, ResumeRefusedUnsettled, "another head"},
		{"the old review lost its marker", func(in *ResumeInput) {
			in.History.Comments[0].Body = strings.Split(in.History.Comments[0].Body, "\n\n<!--")[0]
		}, ResumeRefusedUnsettled, "another head"},
		{"the old review was edited", func(in *ResumeInput) { in.History.Comments[0].Edited = true }, ResumeRefusedUnsettled, "edited"},
		{"the repair push is not confirmed", func(in *ResumeInput) {
			in.Record.Effects[1].State = store.ReviewEffectPending
		}, ResumeRefusedUnsettled, ""},
		{"the repair does not lead to the head of the record", func(in *ResumeInput) {
			in.Record.Effects[1].Target = publishedSHA(2)
			in.Record.Effects[1].Key = repairKey(in.Record.Effects[1].HeadSHA, in.Record.Effects[1].Target)
		}, ResumeRefusedRecord, ""},
		{"the record lost the old review", func(in *ResumeInput) {
			in.Record.Effects = in.Record.Effects[1:]
		}, ResumeRefusedUnsettled, "another head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl, w := run(t)
			in := loopResume(t, rl, w, "")
			tc.mutate(&in)
			wantRefusal(t, in, tc.code, tc.detail)
		})
	}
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
