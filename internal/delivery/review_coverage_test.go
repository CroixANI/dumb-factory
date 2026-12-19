package delivery

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// newMarkedLoopAt is newMarkedLoopOn for a state directory the test owns, so
// that it can release the lock and open the records again like a restart.
func newMarkedLoopAt(t *testing.T, root string, maxRounds int, rev *fakeReviewer, coder *fakeCoder, gh *fakeGH) (*recordedLoop, *commentWorld) {
	t.Helper()
	lock, err := store.AcquireRepoLock(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
	rl := withCheckpoint(newTestLoop(t, maxRounds, rev, coder, gh), lock, recs)
	w := &commentWorld{gh: gh, viewer: github.PRActor{Login: "factory-bot", Type: "User"}}
	rl.comment = w.post
	rl.checkpoint.reads = commentReads{evidence: w.evidence, history: w.history}
	return rl, w
}

// restart ends the owner of rl and returns the records the next owner of the
// same state directory sees.
func restart(t *testing.T, rl *recordedLoop, root string) *store.ReviewRecords {
	t.Helper()
	if err := rl.lock.Release(); err != nil {
		t.Fatal(err)
	}
	lock, err := store.AcquireRepoLock(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	recs, err := lock.ReviewRecords()
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func wantCoverage(t *testing.T, when string, rec store.ReviewRecord, coverage store.ReviewCoverage) {
	t.Helper()
	if rec.Coverage != coverage || rec.ReconciliationCandidate() != (coverage == store.ReviewCoverageIntentsV1) || !rec.Interim {
		t.Errorf("%s: coverage = %q, candidate = %v, interim = %v; want %q and interim", when, rec.Coverage, rec.ReconciliationCandidate(), rec.Interim, coverage)
	}
}

func wantEscalation(t *testing.T, when string, rec store.ReviewRecord, kind store.ReviewEscalationKind, reason escalationReason) {
	t.Helper()
	if rec.Escalation == nil || rec.Escalation.Kind != kind || rec.Escalation.Reason != string(reason) {
		t.Errorf("%s: escalation = %+v, want %s %q", when, rec.Escalation, kind, reason)
	}
}

// TestReviewCoverageOnlyAFullyInstrumentedRunIsACandidate follows a two-round
// review that ends in a handoff. With comment reads every record of the run
// names the positive coverage; without them the run records pushes and labels
// but cannot track its comments, so none of its records may claim coverage.
func TestReviewCoverageOnlyAFullyInstrumentedRunIsACandidate(t *testing.T) {
	t.Run("comments tracked", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
		rl, w := newMarkedLoop(t, 2, rev, successCoder())
		var seen []store.ReviewRecord
		w.onPost = func(*commentWorld, int, string) (bool, error) {
			seen = append(seen, rl.load(t))
			return true, nil
		}
		rev.onCall = func() { seen = append(seen, rl.load(t)) }
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		seen = append(seen, rl.load(t))
		if len(seen) < 5 || rl.warnings() != 0 {
			t.Fatalf("records seen = %d, warnings = %d", len(seen), rl.warnings())
		}
		for i, rec := range seen {
			wantCoverage(t, "record "+string(rune('0'+i)), rec, store.ReviewCoverageIntentsV1)
		}
	})
	t.Run("comments untracked", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
		rl := newRecordedLoop(t, 2, rev, successCoder(), &fakeGH{})
		rev.onCall = func() { wantCoverage(t, "during the review", rl.load(t), store.ReviewCoverageNone) }
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		final := rl.load(t)
		wantCoverage(t, "after the handoff", final, store.ReviewCoverageNone)
		if len(final.Effects) == 0 {
			t.Error("the run recorded no effects at all; the test would prove nothing")
		}
	})
}

func TestProductionCheckpointTracksItsComments(t *testing.T) {
	if !productionCommentReads().usable() {
		t.Fatal("the production reads cannot confirm a comment, so no production record could claim coverage")
	}
}

// TestReviewEscalationRecordKeepsWhyTheFactoryStopped checks the facts that
// tell a technical stop from a handoff. The reason is saved before the
// escalation comment is posted, and the label effect is the same either way: a
// label alone never says which one it was.
func TestReviewEscalationRecordKeepsWhyTheFactoryStopped(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name   string
		rounds int
		rev    func() *fakeReviewer
		coder  func() *fakeCoder
		kind   store.ReviewEscalationKind
		reason escalationReason
		phase  store.ReviewPhase
		round  int
	}{
		{
			name: "round budget spent", rounds: 2,
			rev: func() *fakeReviewer {
				return &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
			},
			coder: successCoder,
			kind:  store.ReviewEscalationHandoff, reason: roundsExhausted, phase: store.ReviewPhaseVerdict, round: 2,
		},
		{
			name: "reviewer failed", rounds: 3,
			rev:   func() *fakeReviewer { return &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{boom}} },
			coder: successCoder,
			kind:  store.ReviewEscalationTechnical, reason: reviewerFailed, phase: store.ReviewPhaseReview, round: 1,
		},
		{
			name: "coder failed", rounds: 3,
			rev:   func() *fakeReviewer { return &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}} },
			coder: func() *fakeCoder { return &fakeCoder{err: boom} },
			kind:  store.ReviewEscalationTechnical, reason: fixFailed, phase: store.ReviewPhaseFix, round: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl, w := newMarkedLoop(t, tc.rounds, tc.rev(), tc.coder())
			var atPost store.ReviewRecord
			posted := false
			w.onPost = func(_ *commentWorld, _ int, body string) (bool, error) {
				if strings.Contains(body, "automation stopped") {
					atPost, posted = rl.load(t), true
				}
				return true, nil
			}
			if got := rl.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			if !posted {
				t.Fatal("no escalation comment was posted")
			}
			wantEscalation(t, "when the escalation comment was posted", atPost, tc.kind, tc.reason)
			if len(atPost.Effects) == 0 || atPost.Effects[len(atPost.Effects)-1].Kind != store.ReviewEffectComment ||
				atPost.Effects[len(atPost.Effects)-1].State != store.ReviewEffectPending {
				t.Errorf("the escalation reason must be saved together with or before the comment intent: %+v", atPost.Effects)
			}

			final := rl.load(t)
			wantEscalation(t, "at the end", final, tc.kind, tc.reason)
			wantCoverage(t, "at the end", final, store.ReviewCoverageIntentsV1)
			if final.Phase != tc.phase || final.Round != tc.round {
				t.Errorf("phase = %s round = %d, want %s %d", final.Phase, final.Round, tc.phase, tc.round)
			}
			n := len(final.Effects)
			if n < 2 || final.Effects[n-1].Kind != store.ReviewEffectLabel || final.Effects[n-1].State != store.ReviewEffectConfirmed ||
				final.Effects[n-2].Kind != store.ReviewEffectComment || final.Effects[n-2].State != store.ReviewEffectConfirmed {
				t.Errorf("the handoff comment and label must end confirmed: %+v", final.Effects)
			}
			if rl.warnings() != 0 || len(w.gh.labels) != 1 {
				t.Errorf("warnings = %d, labels = %v", rl.warnings(), w.gh.labels)
			}
		})
	}
}

// TestReviewEscalationReasonIsRecordedWithoutCommentReads checks the run that
// cannot track its comments: the reason is saved by itself before the plain
// comment, and the record claims no coverage.
func TestReviewEscalationReasonIsRecordedWithoutCommentReads(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{errors.New("boom")}}
	rl := newRecordedLoop(t, 3, rev, successCoder(), &fakeGH{})
	var atPost store.ReviewRecord
	rl.comment = func(context.Context, string, string, string) error {
		atPost = rl.load(t)
		return nil
	}
	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	wantEscalation(t, "when the plain comment was posted", atPost, store.ReviewEscalationTechnical, reviewerFailed)
	final := rl.load(t)
	wantEscalation(t, "at the end", final, store.ReviewEscalationTechnical, reviewerFailed)
	wantCoverage(t, "at the end", final, store.ReviewCoverageNone)
}

// TestReviewEscalationClassesFailClosed pins which reasons are technical. The
// default is a handoff, so a reason added later is never retried by mistake.
func TestReviewEscalationClassesFailClosed(t *testing.T) {
	for reason, want := range map[escalationReason]store.ReviewEscalationKind{
		promptFailed: store.ReviewEscalationTechnical, reviewerFailed: store.ReviewEscalationTechnical,
		readyFailed: store.ReviewEscalationTechnical, fixFailed: store.ReviewEscalationTechnical,
		fixIncomplete: store.ReviewEscalationTechnical, wrongFixBranch: store.ReviewEscalationTechnical,
		pushFailed: store.ReviewEscalationTechnical, headUnverified: store.ReviewEscalationTechnical,
		conflictCheckFailed: store.ReviewEscalationTechnical, conflictRepairFailed: store.ReviewEscalationTechnical,
		conflictDraftFailed: store.ReviewEscalationTechnical, conflictPushFailed: store.ReviewEscalationTechnical,

		// A blocked write or lost eligibility can mean a human hold.
		prWriteBlocked: store.ReviewEscalationHandoff, conflictIneligible: store.ReviewEscalationHandoff,

		roundsExhausted: store.ReviewEscalationHandoff, headChanged: store.ReviewEscalationHandoff,
		pauseHeadMoved: store.ReviewEscalationHandoff, conflictRepairsExhausted: store.ReviewEscalationHandoff,
		conflictAmbiguous: store.ReviewEscalationHandoff, conflictUnsafe: store.ReviewEscalationHandoff,
		"a reason added later": store.ReviewEscalationHandoff,
	} {
		if got := escalationKind(reason); got != want {
			t.Errorf("escalationKind(%q) = %s, want %s", reason, got, want)
		}
	}
}

// TestReviewRecordsOfInterruptedAndApprovedRunsSurviveARestart checks what the
// next owner sees. An interrupted review is a candidate with no escalation, a
// pending Ready of the approved head too, and an older record without coverage
// is not one.
func TestReviewRecordsOfInterruptedAndApprovedRunsSurviveARestart(t *testing.T) {
	t.Run("interrupted before a verdict", func(t *testing.T) {
		root := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{context.Canceled}, onCall: cancel}
		rl, _ := newMarkedLoopAt(t, root, 3, rev, successCoder(), &fakeGH{})
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		rec := loadRecord(t, restart(t, rl, root), 9)
		wantInterim(t, rec, store.ReviewPhaseReview, 1, 3, publishedSHA(0))
		wantCoverage(t, "after the restart", rec, store.ReviewCoverageIntentsV1)
		if rec.Escalation != nil || rl.warnings() != 0 {
			t.Errorf("an interrupted review is not an escalation: %+v, warnings = %d", rec.Escalation, rl.warnings())
		}
	})
	t.Run("approved head with Ready interrupted", func(t *testing.T) {
		root := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rl, _ := newMarkedLoopAt(t, root, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}}, successCoder(), &fakeGH{})
		rl.ready = func(context.Context, string, string) error {
			cancel()
			return context.Canceled
		}
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		rec := loadRecord(t, restart(t, rl, root), 9)
		if rec.Phase != store.ReviewPhaseApproved || rec.HeadSHA != publishedSHA(0) || rec.Verdict == nil || rec.Verdict.Verdict != store.ReviewVerdictApprove {
			t.Fatalf("record = %+v, want the approval of the current head", rec)
		}
		wantEffects(t, "after the restart", rec,
			commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
			readyEffect(1, publishedSHA(0), store.ReviewEffectPending))
		wantCoverage(t, "after the restart", rec, store.ReviewCoverageIntentsV1)
	})
	t.Run("record of an older build", func(t *testing.T) {
		root := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{context.Canceled}, onCall: cancel}
		rl, _ := newMarkedLoopAt(t, root, 3, rev, successCoder(), &fakeGH{})
		rl.run(ctx)
		path := rl.recordPath()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		old := strings.Replace(string(data), "  \"coverage\": \"intents-v1\",\n", "", 1)
		if old == string(data) {
			t.Fatalf("no coverage in the record:\n%s", data)
		}
		recs := restart(t, rl, root)
		if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		rec := loadRecord(t, recs, 9)
		wantCoverage(t, "record without the field", rec, store.ReviewCoverageNone)
	})
}

// TestReviewCoverageLapsesWhenTheRunCannotRecordAWrite follows runs that go on
// with a write the record does not show. The record keeps its facts but lapses,
// so what it does not show is unknown, never absent.
func TestReviewCoverageLapsesWhenTheRunCannotRecordAWrite(t *testing.T) {
	t.Run("comment that cannot be proven", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
		rl, w := newMarkedLoop(t, 2, rev, successCoder())
		// The first comment is accepted but never shows up in the history.
		w.onPost = func(_ *commentWorld, n int, _ string) (bool, error) { return n != 1, nil }
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		// The review went on: a fix was pushed and the handoff written.
		if len(w.gh.pushes) != 1 || len(w.gh.labels) != 1 || len(w.posts) != 3 {
			t.Fatalf("pushes = %v, labels = %v, posts = %d; the run must go on unchanged", w.gh.pushes, w.gh.labels, len(w.posts))
		}
		rec := rl.load(t)
		wantCoverage(t, "after the unproven comment", rec, store.ReviewCoverageLapsed)
		if rec.Round != 1 || rec.Phase != store.ReviewPhaseVerdict || rec.Escalation != nil {
			t.Errorf("round = %d, phase = %s, escalation = %+v; the record must stay as the last proven step", rec.Round, rec.Phase, rec.Escalation)
		}
		wantEffects(t, "after the unproven comment", rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
		if rl.warnings() != 1 {
			t.Errorf("warnings = %d, want one\n%s", rl.warnings(), logText(rl.logs))
		}
	})
	t.Run("failed push", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
		rl, w := newMarkedLoop(t, 3, rev, successCoder())
		w.gh.pushErr = errors.New("rejected")
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		rec := rl.load(t)
		wantCoverage(t, "after the failed push", rec, store.ReviewCoverageLapsed)
		if rec.Phase != store.ReviewPhasePush || rec.Escalation != nil || len(w.gh.labels) != 1 {
			t.Errorf("phase = %s, escalation = %+v, labels = %v; the handoff after a stop is not recorded", rec.Phase, rec.Escalation, w.gh.labels)
		}
		wantEffects(t, "after the failed push", rec,
			commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
			pushEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectPending))
	})
	t.Run("verdict that does not fit a record", func(t *testing.T) {
		huge := requestChanges()
		huge.Comments[0].Comment = strings.Repeat("x", store.MaxReviewFindingBytes+1)
		rev := &fakeReviewer{results: []*runner.ReviewResult{huge, requestChanges()}}
		rl, w := newMarkedLoop(t, 2, rev, successCoder())
		if got := rl.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if len(w.gh.pushes) != 1 || len(w.gh.labels) != 1 {
			t.Fatalf("pushes = %v, labels = %v; the run must go on unchanged", w.gh.pushes, w.gh.labels)
		}
		// The failed save left the round start; it only lapsed.
		rec := rl.load(t)
		wantInterim(t, rec, store.ReviewPhaseReview, 1, 2, publishedSHA(0))
		wantCoverage(t, "after the failed save", rec, store.ReviewCoverageLapsed)
		if rl.warnings() != 1 {
			t.Errorf("warnings = %d, want one", rl.warnings())
		}
	})
	t.Run("record replaced by another writer", func(t *testing.T) {
		rl, _ := newMarkedLoop(t, 3, &fakeReviewer{}, successCoder())
		head := publishedSHA(0)
		rl.checkpoint.roundStarted(1, 3, head)
		other := rl.load(t)
		other.Round = 2
		stored, err := rl.recs.Save(other)
		if err != nil {
			t.Fatal(err)
		}
		rl.checkpoint.verdictReached(1, 3, head, "codex", "m1", approve())
		after := rl.load(t)
		if after.Revision != stored.Revision || after.Coverage != store.ReviewCoverageIntentsV1 || after.Round != 2 {
			t.Errorf("the record of another writer was changed: %+v", after)
		}
		if rl.warnings() != 1 {
			t.Errorf("warnings = %d, want one", rl.warnings())
		}
	})
}

// TestReviewCheckpointNamesAWriteItCannotRecord drives the checkpoint directly
// to the places where a write would go ahead without an intent. Each of them
// lapses the record, once, and stops further records of the run.
func TestReviewCheckpointNamesAWriteItCannotRecord(t *testing.T) {
	head := publishedSHA(0)
	for _, tc := range []struct {
		name string
		do   func(c *reviewCheckpoint)
	}{
		{"comment of a round the record has not reached", func(c *reviewCheckpoint) {
			if body, p := c.commentIntent(ReviewMarkerEscalation, 2, "visible"); body != "visible" || p != nil {
				t.Errorf("comment = %q, %v; want it plain", body, p)
			}
		}},
		{"comment after the head was superseded", func(c *reviewCheckpoint) {
			c.observeHead(publishedSHA(1))
			if body, p := c.commentIntent(ReviewMarkerEscalation, 1, "visible"); body != "visible" || p != nil {
				t.Errorf("comment = %q, %v; want it plain", body, p)
			}
		}},
		{"label of a round the record has not reached", func(c *reviewCheckpoint) {
			if c.labelIntent(2, automationStoppedLabel) != nil {
				t.Error("a label was recorded for another round")
			}
		}},
		{"label after the head was superseded", func(c *reviewCheckpoint) {
			c.observeHead(publishedSHA(1))
			if c.labelIntent(1, automationStoppedLabel) != nil {
				t.Error("a label was recorded for a superseded head")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl, _ := newMarkedLoop(t, 3, &fakeReviewer{}, successCoder())
			rl.checkpoint.roundStarted(1, 3, head)
			tc.do(rl.checkpoint)
			rec := rl.load(t)
			wantCoverage(t, "after the unrecorded write", rec, store.ReviewCoverageLapsed)
			if rec.Phase != store.ReviewPhaseReview || len(rec.Effects) != 0 || rl.warnings() != 1 {
				t.Errorf("phase = %s, effects = %+v, warnings = %d; want the round start, no effect, one warning", rec.Phase, rec.Effects, rl.warnings())
			}
			// Nothing more is recorded, so a later record cannot claim more.
			rl.checkpoint.verdictReached(1, 3, head, "codex", "m1", approve())
			if got := rl.load(t); got.Revision != rec.Revision || got.Phase != store.ReviewPhaseReview {
				t.Errorf("a lapsed run kept recording: %+v", got)
			}
		})
	}
	t.Run("nothing to lapse before a record exists", func(t *testing.T) {
		rl, _ := newMarkedLoop(t, 3, &fakeReviewer{}, successCoder())
		if _, p := rl.checkpoint.commentIntent(ReviewMarkerEscalation, 1, "visible"); p != nil {
			t.Error("a comment was recorded without a record")
		}
		if rl.checkpoint.labelIntent(1, automationStoppedLabel) != nil {
			t.Error("a label was recorded without a record")
		}
		if _, err := rl.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) || rl.warnings() != 0 {
			t.Errorf("record error = %v, warnings = %d; want no record and no warning", err, rl.warnings())
		}
	})
	t.Run("comments that are not tracked claim nothing to lose", func(t *testing.T) {
		rl := newRecordedLoop(t, 3, &fakeReviewer{}, successCoder(), &fakeGH{})
		rl.checkpoint.roundStarted(1, 3, head)
		if body, p := rl.checkpoint.commentIntent(ReviewMarkerEscalation, 2, "visible"); body != "visible" || p != nil || rl.warnings() != 0 {
			t.Errorf("comment = %q, %v, warnings = %d", body, p, rl.warnings())
		}
		wantCoverage(t, "untracked comments", rl.load(t), store.ReviewCoverageNone)
	})
}

// TestReviewEscalationIntentRecordsOnlyWhatTheRecordShows checks the guards of
// the escalation reason: it needs this run's record of the round at the head
// the factory holds with nothing pending, and nothing else is written.
func TestReviewEscalationIntentRecordsOnlyWhatTheRecordShows(t *testing.T) {
	head := publishedSHA(0)
	t.Run("nil checkpoint", func(*testing.T) {
		var c *reviewCheckpoint
		c.escalationIntent(1, reviewerFailed)
	})
	t.Run("another round", func(t *testing.T) {
		rl := newRecordedLoop(t, 3, &fakeReviewer{}, successCoder(), &fakeGH{})
		rl.checkpoint.roundStarted(1, 3, head)
		before := rl.load(t)
		rl.checkpoint.escalationIntent(2, reviewerFailed)
		if got := rl.load(t); got.Revision != before.Revision || got.Escalation != nil {
			t.Errorf("a round the record has not reached was recorded: %+v", got)
		}
	})
	t.Run("superseded head", func(t *testing.T) {
		rl := newRecordedLoop(t, 3, &fakeReviewer{}, successCoder(), &fakeGH{})
		rl.checkpoint.roundStarted(1, 3, head)
		rl.checkpoint.observeHead(publishedSHA(1))
		before := rl.load(t)
		rl.checkpoint.escalationIntent(1, reviewerFailed)
		if got := rl.load(t); got.Revision != before.Revision || got.Escalation != nil {
			t.Errorf("a superseded head was recorded: %+v", got)
		}
	})
	t.Run("pending write", func(t *testing.T) {
		rl := newRecordedLoop(t, 3, &fakeReviewer{}, successCoder(), &fakeGH{})
		rl.checkpoint.roundStarted(1, 3, head)
		if rl.checkpoint.labelIntent(1, automationStoppedLabel) == nil {
			t.Fatal("the label intent was not saved")
		}
		before := rl.load(t)
		rl.checkpoint.escalationIntent(1, reviewerFailed)
		if got := rl.load(t); got.Revision != before.Revision || got.Escalation != nil {
			t.Errorf("an escalation joined a pending write: %+v", got)
		}
	})
	t.Run("recorded once", func(t *testing.T) {
		rl := newRecordedLoop(t, 3, &fakeReviewer{}, successCoder(), &fakeGH{})
		rl.checkpoint.roundStarted(1, 3, head)
		rl.checkpoint.escalationIntent(1, reviewerFailed)
		first := rl.load(t)
		wantEscalation(t, "first", first, store.ReviewEscalationTechnical, reviewerFailed)
		rl.checkpoint.escalationIntent(1, roundsExhausted)
		if got := rl.load(t); got.Revision != first.Revision {
			t.Errorf("the reason of the round was rewritten: %+v", got.Escalation)
		}
	})
}

// TestReviewCoverageSurvivesPauseAndCancellation checks that a run that is
// stopped, and not one that went on writing, keeps its claim: a provider pause
// or a shutdown leaves the record a candidate with the intent it had saved, and
// nothing is lapsed or warned about, because no write followed that the record
// does not show.
func TestReviewCoverageSurvivesPauseAndCancellation(t *testing.T) {
	t.Run("review paused", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{reviewQuota()}}
		rl, _ := newMarkedLoop(t, 3, rev, successCoder())
		if got := rl.run(context.Background()); got != reviewPaused {
			t.Fatalf("outcome = %v, want paused", got)
		}
		rec := rl.load(t)
		wantInterim(t, rec, store.ReviewPhaseReview, 1, 3, publishedSHA(0))
		wantCoverage(t, "paused review", rec, store.ReviewCoverageIntentsV1)
		if rec.Escalation != nil || rl.warnings() != 0 {
			t.Errorf("a pause is not an escalation: %+v, warnings = %d", rec.Escalation, rl.warnings())
		}
	})
	t.Run("fix paused", func(t *testing.T) {
		coder := &fakeCoder{err: skipped("claude", quotaErr(time.Time{}))}
		rl, _ := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, coder)
		if got := rl.run(context.Background()); got != reviewPaused {
			t.Fatalf("outcome = %v, want paused", got)
		}
		rec := rl.load(t)
		if rec.Phase != store.ReviewPhaseFix || rec.Round != 1 || rec.HeadSHA != publishedSHA(0) || rec.Verdict == nil {
			t.Errorf("record = %+v, want the fix start of round 1", rec)
		}
		wantCoverage(t, "paused fix", rec, store.ReviewCoverageIntentsV1)
		if rec.Escalation != nil || rl.warnings() != 0 {
			t.Errorf("a pause is not an escalation: %+v, warnings = %d", rec.Escalation, rl.warnings())
		}
	})
	t.Run("canceled while commenting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
		w.onPost = func(*commentWorld, int, string) (bool, error) {
			cancel()
			return false, context.Canceled
		}
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		rec := rl.load(t)
		wantEffects(t, "canceled comment", rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
		wantCoverage(t, "canceled comment", rec, store.ReviewCoverageIntentsV1)
		if rl.warnings() != 0 {
			t.Errorf("warnings = %d, want none on shutdown", rl.warnings())
		}
	})
	t.Run("canceled while pushing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gh := &fakeGH{}
		rl, _ := newMarkedLoopOn(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
		probe := probePushes(rl, gh)
		probe.after = func(int, string, error) (string, error) {
			cancel()
			return "", ctx.Err()
		}
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		rec := rl.load(t)
		wantPhase(t, "canceled push", rec, store.ReviewPhasePush, 1, publishedSHA(0), publishedSHA(1))
		wantCoverage(t, "canceled push", rec, store.ReviewCoverageIntentsV1)
		if rl.warnings() != 0 {
			t.Errorf("warnings = %d, want none on shutdown", rl.warnings())
		}
	})
	t.Run("canceled while attaching the label", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rl, _ := newMarkedLoop(t, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
		attach := rl.addLabel
		rl.addLabel = func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
			_ = attach(ctx, repo, prURL, label, guard)
			cancel()
			return context.Canceled
		}
		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		rec := rl.load(t)
		wantCoverage(t, "canceled label", rec, store.ReviewCoverageIntentsV1)
		wantEscalation(t, "canceled label", rec, store.ReviewEscalationHandoff, roundsExhausted)
		if n := len(rec.Effects); n == 0 || rec.Effects[n-1].Kind != store.ReviewEffectLabel || rec.Effects[n-1].State != store.ReviewEffectPending || rl.warnings() != 0 {
			t.Errorf("effects = %+v, warnings = %d; want the label pending and quiet", rec.Effects, rl.warnings())
		}
	})
}

// TestReviewCoverageStaysConservativeWhenTheLapseCannotBeSaved breaks the store
// for good after the round start. The review is not affected and logs one
// warning, and the record is exactly the last one that was saved: still a
// candidate by its own claim, although the run went on to push, approve and
// promote. That is the stale case: the record alone proves nothing about what
// it does not show, and a reader must reconcile it with GitHub.
func TestReviewCoverageStaysConservativeWhenTheLapseCannotBeSaved(t *testing.T) {
	root := t.TempDir()
	gh := &fakeGH{}
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	rl, _ := newMarkedLoopAt(t, root, 3, rev, successCoder(), gh)
	var atBreak store.ReviewRecord
	rev.onCall = func() {
		if rev.calls == 1 {
			atBreak = rl.load(t)
			if err := rl.lock.Release(); err != nil {
				t.Fatal(err)
			}
		}
	}

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved: a storage failure must not change the review", got)
	}
	if gh.readies != 1 || len(gh.pushes) != 1 || len(gh.comments) != 2 || len(gh.labels) != 0 {
		t.Fatalf("review was altered: readies=%d pushes=%v comments=%d labels=%v", gh.readies, gh.pushes, len(gh.comments), gh.labels)
	}
	if n := rl.warnings(); n != 1 {
		t.Fatalf("warnings = %d, want exactly one\n%s", n, logText(rl.logs))
	}

	// The next owner finds the record as it was before the break.
	rec := loadRecord(t, restart(t, rl, root), 9)
	if rec.Revision != atBreak.Revision || rec.Phase != store.ReviewPhaseReview || len(rec.Effects) != 0 {
		t.Fatalf("record = %+v, want the unchanged round start", rec)
	}
	wantCoverage(t, "stale record", rec, store.ReviewCoverageIntentsV1)
	// What the record does not show did happen: a fix was pushed and the PR was
	// marked ready. A reader must never read the empty effect list as absence.
	if rec.Verdict != nil || len(gh.pushes) == 0 || gh.readies == 0 {
		t.Errorf("the scenario no longer shows writes behind the record: %+v", rec)
	}
}
