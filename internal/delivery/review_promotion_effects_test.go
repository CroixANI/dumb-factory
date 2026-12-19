package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const (
	lockLostReason  = "the repository ownership lock is no longer held"
	readyUnprovenAs = "the Ready promotion stays unconfirmed"
	labelUnprovenAs = "the label stays unconfirmed"
)

func readyEffect(round int, head string, state store.ReviewEffectState) store.ReviewEffect {
	return store.ReviewEffect{Key: "ready:" + head, Kind: store.ReviewEffectReady, State: state, Round: round, HeadSHA: head}
}

func labelEffect(round int, head string, state store.ReviewEffectState) store.ReviewEffect {
	return store.ReviewEffect{
		Key: "label:" + head + ":" + automationStoppedLabel, Kind: store.ReviewEffectLabel, State: state,
		Round: round, HeadSHA: head, Target: automationStoppedLabel,
	}
}

func with(effects []store.ReviewEffect, more ...store.ReviewEffect) []store.ReviewEffect {
	return append(append([]store.ReviewEffect(nil), effects...), more...)
}

// promotionLoop is a recorded loop that may confirm its comments, on a fake
// GitHub the test owns. comments are the confirmed effects of the round's
// review comment, which only a marked loop records.
type promotionLoop struct {
	*recordedLoop
	gh       *fakeGH
	world    *commentWorld
	comments []store.ReviewEffect
}

func newPromotionLoop(t *testing.T, marked bool, maxRounds int, rev *fakeReviewer) *promotionLoop {
	t.Helper()
	gh := &fakeGH{}
	p := &promotionLoop{gh: gh}
	if marked {
		p.recordedLoop, p.world = newMarkedLoopOn(t, maxRounds, rev, successCoder(), gh)
		p.comments = []store.ReviewEffect{commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1")}
	} else {
		p.recordedLoop = newRecordedLoop(t, maxRounds, rev, successCoder(), gh)
	}
	return p
}

// race scripts the Ready write and the reads after it.
func (p *promotionLoop) race(applied bool, err error) *readyRace {
	r := newReadyRace(p.gh, applied, err)
	p.ready = r.ready
	p.snapshot = r.snapshot
	return r
}

func (p *promotionLoop) warningText() string { return logText(p.logs) }

func (p *promotionLoop) assertQuiet(t *testing.T) {
	t.Helper()
	if p.warnings() != 0 {
		t.Errorf("unexpected warning:\n%s", p.warningText())
	}
}

// assertOneFixedWarning checks the single warning of the run: it names the
// reason and nothing from the review, GitHub or the errors that were returned.
func (p *promotionLoop) assertOneFixedWarning(t *testing.T, reason string) {
	t.Helper()
	text := p.warningText()
	if p.warnings() != 1 || !strings.Contains(text, reason) {
		t.Errorf("warnings = %d, want exactly one naming %q:\n%s", p.warnings(), reason, text)
	}
	for _, leaked := range []string{"private-marker", "looks good", "missing tests", "add a test for X", publishedSHA(0), "feat/issue-7-x", "HTTP 502"} {
		if strings.Contains(text, leaked) {
			t.Errorf("warning exposes %q:\n%s", leaked, text)
		}
	}
}

// TestReviewApprovalAndReadyIntentAreSavedBeforePromotion follows an approval
// to Ready: the approved phase and the pending Ready effect for the approved
// head are stored right before the one Ready write, after the final head check,
// the success confirms the effect before the record is retired, and the record
// stays interim.
func TestReviewApprovalAndReadyIntentAreSavedBeforePromotion(t *testing.T) {
	for _, marked := range []bool{false, true} {
		name := "comments untracked"
		if marked {
			name = "comments tracked"
		}
		t.Run(name, func(t *testing.T) {
			p := newPromotionLoop(t, marked, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
			var atReady store.ReviewRecord
			var checksAtReady int
			ready := p.ready
			p.ready = func(ctx context.Context, repo, prURL string) error {
				atReady, checksAtReady = p.load(t), p.gh.verifies
				return ready(ctx, repo, prURL)
			}

			got := p.rounds(context.Background())
			if got != reviewApproved {
				t.Fatalf("outcome = %v, want approved", got)
			}
			head := publishedSHA(0)
			wantPhase(t, "at Ready", atReady, store.ReviewPhaseApproved, 1, head, "")
			wantEffects(t, "at Ready", atReady, with(p.comments, readyEffect(1, head, store.ReviewEffectPending))...)
			if v := atReady.Verdict; v == nil || v.Verdict != store.ReviewVerdictApprove || v.Provider != "codex" || v.Model != "m1" || v.Summary != "looks good" {
				t.Errorf("approval at Ready = %+v", v)
			}
			if checksAtReady != 3 {
				t.Errorf("local head checks before Ready = %d, want the round head and the two review checks", checksAtReady)
			}

			// Confirmed in the record before anything retires it.
			final := p.load(t)
			wantPhase(t, "after Ready", final, store.ReviewPhaseApproved, 1, head, "")
			wantEffects(t, "after Ready", final, with(p.comments, readyEffect(1, head, store.ReviewEffectConfirmed))...)
			if final.Revision != atReady.Revision+1 {
				t.Errorf("revision after Ready = %d, want %d", final.Revision, atReady.Revision+1)
			}
			p.checkpoint.finish(got)
			p.assertRetired(t)
			if p.gh.readies != 1 || len(p.gh.labels) != 0 {
				t.Errorf("readies = %d, labels = %v, want one Ready and no label", p.gh.readies, p.gh.labels)
			}
			p.assertQuiet(t)
		})
	}
}

// TestReviewReadyLostResponseIsConfirmedByTheExistingReconciliation covers a
// Ready that GitHub applied while the response was lost: the one existing read
// proves it, the effect is confirmed from that proof (no new read, no second
// Ready) and the record is retired only afterwards.
func TestReviewReadyLostResponseIsConfirmedByTheExistingReconciliation(t *testing.T) {
	p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
	race := p.race(true, errors.New("private-marker: connection reset"))

	got := p.rounds(context.Background())
	if got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	head := publishedSHA(0)
	final := p.load(t)
	wantPhase(t, "after the lost response", final, store.ReviewPhaseApproved, 1, head, "")
	wantEffects(t, "after the lost response", final, with(p.comments, readyEffect(1, head, store.ReviewEffectConfirmed))...)
	if p.gh.readies != 1 || race.reads() != 1 {
		t.Errorf("Ready writes = %d, reads after the write = %d, want one each", p.gh.readies, race.reads())
	}
	p.checkpoint.finish(got)
	p.assertRetired(t)
	p.assertQuiet(t)
}

// TestReviewReadyThatStaysUnprovenKeepsTheIntentPending covers a Ready that
// failed and that the one reconciliation read cannot prove (rejected write,
// moved head, unreadable PR). The review ends exactly as before, the effect
// stays pending in a retained record, the escalation comment and label that
// follow are not recorded (their keys would be a second pending effect) and the
// first failure warns once with fixed text.
func TestReviewReadyThatStaysUnprovenKeepsTheIntentPending(t *testing.T) {
	readErr := errors.New("gh pr view: timeout")
	for _, tc := range []struct {
		name       string
		applied    bool
		readErr    map[int]error
		adjust     func(s *github.PRSnapshot)
		wantPosts  int
		wantLabels int
	}{
		{"rejected write", false, nil, nil, 2, 1},
		{"moved head", true, nil, func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(3) }, 1, 0},
		{"unreadable then Draft", false, map[int]error{1: readErr}, nil, 2, 1},
		{"unreadable then Ready", true, map[int]error{1: readErr}, nil, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
			race := p.race(tc.applied, errors.New("private-marker: connection reset"))
			race.readErr = tc.readErr
			if tc.adjust != nil {
				race.afterWrite = func(_ int, s *github.PRSnapshot) { tc.adjust(s) }
			}

			if got := p.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			head := publishedSHA(0)
			rec := p.load(t)
			wantPhase(t, "after the failed Ready", rec, store.ReviewPhaseApproved, 1, head, "")
			wantEffects(t, "after the failed Ready", rec, with(p.comments, readyEffect(1, head, store.ReviewEffectPending))...)
			if p.gh.readies != 1 || len(p.world.posts) != tc.wantPosts || len(p.gh.labels) != tc.wantLabels {
				t.Errorf("Ready writes = %d, posts = %d, labels = %v; want the unchanged escalation (%d posts, %d labels)",
					p.gh.readies, len(p.world.posts), p.gh.labels, tc.wantPosts, tc.wantLabels)
			}
			for _, post := range p.world.posts[1:] {
				if strings.Contains(post, "dumb-factory:review-effect") {
					t.Errorf("a comment was marked while the Ready effect was pending: %q", post)
				}
			}
			p.assertOneFixedWarning(t, readyUnprovenAs)
		})
	}
}

// TestReviewReadyEndedPRRetiresTheRecordWithoutWarning: a merge or closure seen
// while reconciling the Ready write is a confirmed terminal outcome. The
// pending intent is retired with the record and nothing warns.
func TestReviewReadyEndedPRRetiresTheRecordWithoutWarning(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  reviewOutcome
	}{{"MERGED", reviewMerged}, {"CLOSED", reviewClosed}} {
		t.Run(tc.state, func(t *testing.T) {
			p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
			race := p.race(true, errors.New("lost"))
			race.afterWrite = func(_ int, s *github.PRSnapshot) { s.State = tc.state }
			var atEnd store.ReviewRecord
			race.onRead = func(int) { atEnd = p.load(t) }

			if got := p.run(context.Background()); got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
			wantEffects(t, "while reconciling", atEnd, with(p.comments, readyEffect(1, publishedSHA(0), store.ReviewEffectPending))...)
			p.assertRetired(t)
			p.assertQuiet(t)
		})
	}
}

// TestReviewReadyCancellationKeepsThePendingIntentQuietly: shutdown during the
// write or during the reconciliation read leaves the intent pending, reads and
// writes nothing more and does not warn.
func TestReviewReadyCancellationKeepsThePendingIntentQuietly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(p *promotionLoop, cancel context.CancelFunc)
	}{
		{"during the write", func(p *promotionLoop, cancel context.CancelFunc) {
			p.race(true, context.Canceled).onWrite = cancel
		}},
		{"during the reconciliation read", func(p *promotionLoop, cancel context.CancelFunc) {
			p.race(true, errors.New("lost")).onRead = func(int) { cancel() }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
			tc.setup(p, cancel)

			if got := p.run(ctx); got != reviewCanceled {
				t.Fatalf("outcome = %v, want canceled", got)
			}
			rec := p.load(t)
			wantPhase(t, "after shutdown", rec, store.ReviewPhaseApproved, 1, publishedSHA(0), "")
			wantEffects(t, "after shutdown", rec, with(p.comments, readyEffect(1, publishedSHA(0), store.ReviewEffectPending))...)
			if p.gh.readies != 1 || len(p.gh.labels) != 0 || len(p.world.posts) != 1 {
				t.Errorf("readies = %d, labels = %v, posts = %d, want no write after shutdown", p.gh.readies, p.gh.labels, len(p.world.posts))
			}
			p.assertQuiet(t)
		})
	}
}

// TestReviewApprovalIsNeverSavedForAHeadThatMovedOrWasRepaired: the approval
// is stored only after the final head check, and an approval of the old head is
// never carried to a repaired one.
func TestReviewApprovalIsNeverSavedForAHeadThatMovedOrWasRepaired(t *testing.T) {
	t.Run("head moved before Ready", func(t *testing.T) {
		p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
		// Checks: round head (1), after the review (2), before Ready (3).
		p.gh.headFn = func(call int) (string, error) {
			if call >= 2 {
				return publishedSHA(5), nil
			}
			return publishedSHA(0), nil
		}
		if got := p.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		rec := p.load(t)
		if rec.Phase == store.ReviewPhaseApproved {
			t.Errorf("a moved head was recorded as approved: %+v", rec)
		}
		for _, e := range rec.Effects {
			if e.Kind == store.ReviewEffectReady {
				t.Errorf("a Ready effect exists for a head that never reached Ready: %+v", e)
			}
		}
		if p.gh.readies != 0 {
			t.Errorf("Ready writes = %d, want none", p.gh.readies)
		}
	})
	t.Run("repaired after approval", func(t *testing.T) {
		rev := &fakeReviewer{results: []*runner.ReviewResult{approve(), approve()}}
		h := newRepairHarness(t, 3, rev)
		h.use(h.r, func(call int, _ string) bool { return call == 2 })
		var atReady store.ReviewRecord
		ready := h.rl.ready
		h.rl.ready = func(ctx context.Context, repo, prURL string) error {
			atReady = h.rl.load(t)
			return ready(ctx, repo, prURL)
		}
		if got := h.rl.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved", got)
		}
		old, repaired := publishedSHA(0), publishedSHA(1)
		wantPhase(t, "at Ready", atReady, store.ReviewPhaseApproved, 1, repaired, "")
		wantEffects(t, "at Ready", atReady,
			commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
			repairEffect(1, old, repaired, store.ReviewEffectConfirmed),
			commentEffect(t, roundMarker(ReviewMarkerReview, 1, 1), store.ReviewEffectConfirmed, "IC_2"),
			readyEffect(1, repaired, store.ReviewEffectPending))
		h.rl.assertRetired(t)
	})
}

// TestReviewApprovalWithUnconfirmedCommentRecordsNoReady: a review comment that
// could not be proven stops recording, so the approval and Ready are not
// recorded and the promotion runs as before.
func TestReviewApprovalWithUnconfirmedCommentRecordsNoReady(t *testing.T) {
	p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
	p.world.onPost = func(*commentWorld, int, string) (bool, error) { return false, errors.New("private-marker: lost") }
	var atReady store.ReviewRecord
	ready := p.ready
	p.ready = func(ctx context.Context, repo, prURL string) error {
		atReady = p.load(t)
		return ready(ctx, repo, prURL)
	}

	if got := p.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	wantPhase(t, "at Ready", atReady, store.ReviewPhaseVerdict, 1, publishedSHA(0), "")
	wantEffects(t, "at Ready", atReady, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectPending, ""))
	if p.gh.readies != 1 {
		t.Errorf("Ready writes = %d, want 1", p.gh.readies)
	}
	p.assertOneFixedWarning(t, "the comment write failed or its outcome is unknown")
	p.assertRetired(t)
}

// TestReviewApprovalStorageFailuresNeverChangeThePromotion injects failures
// right before the approval intent and right before its confirmation. Ready is
// still written exactly once, the outcome is unchanged and one fixed-text
// warning is logged.
func TestReviewApprovalStorageFailuresNeverChangeThePromotion(t *testing.T) {
	breakStorage := map[string]func(t *testing.T, p *promotionLoop){
		"ownership lost": func(t *testing.T, p *promotionLoop) {
			if err := p.lock.Release(); err != nil {
				t.Fatal(err)
			}
		},
		"directory replaced": func(t *testing.T, p *promotionLoop) {
			dir := filepath.Dir(p.recordPath())
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, breakIt := range breakStorage {
		t.Run(name+" before the intent", func(t *testing.T) {
			p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
			checkout := p.checkoutHead
			p.checkoutHead = func(ctx context.Context, repo, workDir, branch string) (string, error) {
				// The third check is the last one before the intent is saved.
				if p.gh.verifies == 2 {
					breakIt(t, p)
				}
				return checkout(ctx, repo, workDir, branch)
			}
			if got := p.run(context.Background()); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved: storage must not change the result", got)
			}
			if p.gh.readies != 1 || len(p.gh.labels) != 0 {
				t.Errorf("readies = %d, labels = %v", p.gh.readies, p.gh.labels)
			}
			if p.warnings() != 1 {
				t.Errorf("warnings = %d, want one:\n%s", p.warnings(), p.warningText())
			}
		})
		t.Run(name+" before the confirmation", func(t *testing.T) {
			p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
			ready := p.ready
			p.ready = func(ctx context.Context, repo, prURL string) error {
				err := ready(ctx, repo, prURL)
				breakIt(t, p)
				return err
			}
			if got := p.run(context.Background()); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved: storage must not change the result", got)
			}
			if p.gh.readies != 1 || p.warnings() != 1 {
				t.Errorf("readies = %d, warnings = %d, want one each:\n%s", p.gh.readies, p.warnings(), p.warningText())
			}
		})
	}
	t.Run("lock text is fixed", func(t *testing.T) {
		p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
		ready := p.ready
		p.ready = func(ctx context.Context, repo, prURL string) error {
			err := ready(ctx, repo, prURL)
			if rerr := p.lock.Release(); rerr != nil {
				t.Fatal(rerr)
			}
			return err
		}
		if got := p.run(context.Background()); got != reviewApproved {
			t.Fatalf("outcome = %v, want approved", got)
		}
		p.assertOneFixedWarning(t, lockLostReason)
	})
}

// TestReviewHandoffLabelIsRecordedAroundTheAttach follows the escalation of an
// exhausted review: the intent to attach automation-stopped is saved after the
// escalation guard passed and right before the one attach, and the success is
// confirmed after it. The confirmation records only that the call succeeded.
func TestReviewHandoffLabelIsRecordedAroundTheAttach(t *testing.T) {
	for _, marked := range []bool{false, true} {
		name := "comments untracked"
		if marked {
			name = "comments tracked"
		}
		t.Run(name, func(t *testing.T) {
			p := newPromotionLoop(t, marked, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}})
			var atAttach store.ReviewRecord
			attach := p.addLabel
			p.addLabel = func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
				return attach(ctx, repo, prURL, label, func(ctx context.Context) error {
					if err := guard(ctx); err != nil {
						return err
					}
					atAttach = p.load(t)
					return nil
				})
			}

			if got := p.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			head := publishedSHA(0)
			var comments []store.ReviewEffect
			if marked {
				comments = []store.ReviewEffect{
					commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
					commentEffect(t, roundMarker(ReviewMarkerEscalation, 1, 0), store.ReviewEffectConfirmed, "IC_2"),
				}
			}
			wantPhase(t, "before the attach", atAttach, store.ReviewPhaseVerdict, 1, head, "")
			wantEffects(t, "before the attach", atAttach, with(comments, labelEffect(1, head, store.ReviewEffectPending))...)
			final := p.load(t)
			wantPhase(t, "after the attach", final, store.ReviewPhaseVerdict, 1, head, "")
			wantEffects(t, "after the attach", final, with(comments, labelEffect(1, head, store.ReviewEffectConfirmed))...)
			if final.Revision != atAttach.Revision+1 || len(p.gh.labels) != 1 || !final.Interim {
				t.Errorf("revision = %d (was %d), labels = %v, interim = %v", final.Revision, atAttach.Revision, p.gh.labels, final.Interim)
			}
			p.assertQuiet(t)
		})
	}
}

// TestReviewHandoffLabelRefusedByTheGuardIsNotRecorded: when the escalation
// guard refuses the label (a hold appeared), nothing is attached and no label
// effect is saved.
func TestReviewHandoffLabelRefusedByTheGuardIsNotRecorded(t *testing.T) {
	p := newPromotionLoop(t, true, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}})
	holdAfterNote(p.reviewLoop)

	if got := p.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	rec := p.load(t)
	head := publishedSHA(0)
	wantEffects(t, "after the refusal", rec,
		commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
		commentEffect(t, roundMarker(ReviewMarkerEscalation, 1, 0), store.ReviewEffectConfirmed, "IC_2"))
	if rec.HeadSHA != head || len(p.gh.labels) != 0 || !p.writeFailed {
		t.Errorf("head = %s, labels = %v, writeFailed = %v", rec.HeadSHA, p.gh.labels, p.writeFailed)
	}
	// The factory decided to stop and said why before a person put a hold on
	// the PR. The record names no label of the factory, so the hold that is on
	// GitHub is never mistaken for the factory's own handoff.
	wantEscalation(t, "after the refusal", rec, store.ReviewEscalationHandoff, roundsExhausted)
	wantCoverage(t, "after the refusal", rec, store.ReviewCoverageIntentsV1)
	p.assertQuiet(t)
}

// TestReviewHandoffLabelFailuresKeepTheIntentPending: a failed or unknown attach
// is never repeated and never proven, so the intent stays pending, the first
// failure warns once with fixed text and the escalation ends as before.
func TestReviewHandoffLabelFailuresKeepTheIntentPending(t *testing.T) {
	p := newPromotionLoop(t, true, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}})
	p.gh.labelErr = errors.New("gh pr edit: HTTP 502 private-marker")

	if got := p.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	head := publishedSHA(0)
	rec := p.load(t)
	wantEffects(t, "after the failed attach", rec,
		commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
		commentEffect(t, roundMarker(ReviewMarkerEscalation, 1, 0), store.ReviewEffectConfirmed, "IC_2"),
		labelEffect(1, head, store.ReviewEffectPending))
	if len(p.gh.labels) != 1 || !p.writeFailed {
		t.Errorf("label attempts = %d, writeFailed = %v, want one attempt and an operational failure", len(p.gh.labels), p.writeFailed)
	}
	p.assertOneFixedWarning(t, labelUnprovenAs)
}

// TestReviewHandoffLabelCancellationKeepsTheIntentQuietly: shutdown during the
// attach reports cancellation as before and leaves the intent pending.
func TestReviewHandoffLabelCancellationKeepsTheIntentQuietly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newPromotionLoop(t, true, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}})
	attach := p.addLabel
	p.addLabel = func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
		_ = attach(ctx, repo, prURL, label, guard)
		cancel()
		return context.Canceled
	}

	if got := p.run(ctx); got != reviewCanceled {
		t.Fatalf("outcome = %v, want canceled", got)
	}
	rec := p.load(t)
	wantEffects(t, "after shutdown", rec,
		commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"),
		commentEffect(t, roundMarker(ReviewMarkerEscalation, 1, 0), store.ReviewEffectConfirmed, "IC_2"),
		labelEffect(1, publishedSHA(0), store.ReviewEffectPending))
	p.assertQuiet(t)
}

// TestReviewHandoffLabelStorageFailuresNeverChangeTheEscalation breaks storage
// right before the label intent and right before its confirmation: the label is
// attached once, the escalation ends as before and one fixed-text warning is
// logged.
func TestReviewHandoffLabelStorageFailuresNeverChangeTheEscalation(t *testing.T) {
	t.Run("before the intent", func(t *testing.T) {
		p := newPromotionLoop(t, true, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}})
		read := p.snapshot
		released := false
		p.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
			// The guard read right before the label follows the two posts.
			if len(p.world.posts) == 2 && !released {
				released = true
				if err := p.lock.Release(); err != nil {
					t.Fatal(err)
				}
			}
			return read(ctx, repo, prURL)
		}
		if got := p.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if len(p.gh.labels) != 1 || p.writeFailed {
			t.Errorf("labels = %v, writeFailed = %v, want one attach and no failure", p.gh.labels, p.writeFailed)
		}
		p.assertOneFixedWarning(t, lockLostReason)
	})
	t.Run("before the confirmation", func(t *testing.T) {
		p := newPromotionLoop(t, true, 1, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}})
		attach := p.addLabel
		p.addLabel = func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
			err := attach(ctx, repo, prURL, label, guard)
			if rerr := p.lock.Release(); rerr != nil {
				t.Fatal(rerr)
			}
			return err
		}
		if got := p.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if len(p.gh.labels) != 1 || p.writeFailed {
			t.Errorf("labels = %v, writeFailed = %v, want one attach and no failure", p.gh.labels, p.writeFailed)
		}
		p.assertOneFixedWarning(t, lockLostReason)
	})
}

// TestReviewHandoffLabelWithoutAVerifiedCheckpointIsNotRecorded: an escalation
// before any verified round start, for a round the record has not reached, or
// for a head a conflict repair superseded attaches the label as before and
// records nothing about it.
func TestReviewHandoffLabelWithoutAVerifiedCheckpointIsNotRecorded(t *testing.T) {
	t.Run("before any round start", func(t *testing.T) {
		p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
		p.gh.headFn = func(int) (string, error) { return "", errors.New("dirty checkout") }
		if got := p.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		if _, err := p.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) || len(p.gh.labels) != 1 {
			t.Errorf("record error = %v, labels = %v; want no record and the label", err, p.gh.labels)
		}
		p.assertQuiet(t)
	})
	t.Run("for a round the record has not reached", func(t *testing.T) {
		p := newPromotionLoop(t, true, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}})
		p.gh.headFn = func(call int) (string, error) {
			switch {
			case call >= 3:
				return "", errors.New("dirty checkout")
			case call == 2:
				return publishedSHA(1), nil
			}
			return publishedSHA(0), nil
		}
		p.gh.pushHead = publishedSHA(1)
		if got := p.run(context.Background()); got != reviewEscalated {
			t.Fatalf("outcome = %v, want escalated", got)
		}
		rec := p.load(t)
		for _, e := range rec.Effects {
			if e.Kind == store.ReviewEffectLabel {
				t.Errorf("a label effect was recorded for a round the record had not reached: %+v", e)
			}
		}
		if rec.Round != 1 || len(p.gh.labels) != 1 {
			t.Errorf("round = %d, labels = %v", rec.Round, p.gh.labels)
		}
		// The plain escalation comment and the label went ahead without a
		// record: one warning, and the record only lapsed.
		p.assertOneFixedWarning(t, "a comment is posted without a record")
		wantCoverage(t, "after the unrecorded handoff", rec, store.ReviewCoverageLapsed)
	})
}

// TestReviewPromotionIntentsRefuseWhatTheRecordDoesNotShow exercises the
// checkpoint directly: a nil checkpoint does nothing, and neither an approval
// nor a label is recorded without a verified record of the round at the head the
// factory holds. A pending write of the record is never joined by another one,
// a label is never recorded twice and a superseded head records nothing.
func TestReviewPromotionIntentsRefuseWhatTheRecordDoesNotShow(t *testing.T) {
	head := publishedSHA(0)
	t.Run("nil checkpoint", func(t *testing.T) {
		var c *reviewCheckpoint
		c.approvalIntent(1, head)
		c.readyConfirmed()
		c.readyUnproven(context.Background())
		if c.labelIntent(1, automationStoppedLabel) != nil {
			t.Error("a nil checkpoint recorded a label")
		}
		c.labelAttached(context.Background(), &pendingWrite{key: "k"}, nil)
	})
	t.Run("no record", func(t *testing.T) {
		p := newPromotionLoop(t, false, 3, &fakeReviewer{})
		p.checkpoint.approvalIntent(1, head)
		if p.warnings() != 1 || !strings.Contains(p.warningText(), "the approval is not recorded") {
			t.Errorf("approval without a record: warnings = %d:\n%s", p.warnings(), p.warningText())
		}
		if _, err := p.recs.Load(9); !errors.Is(err, store.ErrReviewRecordMissing) {
			t.Errorf("Load = %v, want no record", err)
		}
	})
	t.Run("label without a record or for another round", func(t *testing.T) {
		p := newPromotionLoop(t, false, 3, &fakeReviewer{})
		if p.checkpoint.labelIntent(1, automationStoppedLabel) != nil {
			t.Error("a label was recorded without a record")
		}
		p.checkpoint.roundStarted(1, 3, head)
		if p.checkpoint.labelIntent(2, automationStoppedLabel) != nil {
			t.Error("a label was recorded for a round the record has not reached")
		}
		// The label of a round the record has not reached goes ahead without a
		// record, which the run reports once.
		if p.warnings() != 1 || !strings.Contains(p.warningText(), "the label is attached without a record") || len(p.load(t).Effects) != 0 {
			t.Errorf("warnings = %d, effects = %+v, want one warning and nothing recorded", p.warnings(), p.load(t).Effects)
		}
	})
	t.Run("approval for another head, verdict or round", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			res   *runner.ReviewResult
			round int
			head  string
		}{
			{"another head", approve(), 1, publishedSHA(1)},
			{"another round", approve(), 2, head},
			{"changes requested", requestChanges(), 1, head},
		} {
			p := newPromotionLoop(t, false, 3, &fakeReviewer{})
			p.checkpoint.roundStarted(1, 3, head)
			p.checkpoint.verdictReached(1, 3, head, "codex", "m1", tc.res)
			before := p.load(t)
			p.checkpoint.approvalIntent(tc.round, tc.head)
			if p.warnings() != 1 || !reflectEqualRecord(before, p.load(t)) {
				t.Errorf("%s: warnings = %d or the record changed", tc.name, p.warnings())
			}
			// The Ready write is not tracked afterwards.
			p.checkpoint.readyConfirmed()
			if !reflectEqualRecord(before, p.load(t)) {
				t.Errorf("%s: a Ready confirmation changed the record", tc.name)
			}
		}
	})
	t.Run("pending write", func(t *testing.T) {
		p := newPromotionLoop(t, true, 3, &fakeReviewer{})
		p.checkpoint.roundStarted(1, 3, head)
		p.checkpoint.verdictReached(1, 3, head, "codex", "m1", approve())
		_, pending := p.checkpoint.commentIntent(ReviewMarkerReview, 1, "visible")
		if pending == nil {
			t.Fatal("the comment intent was not saved")
		}
		before := p.load(t)
		if p.checkpoint.labelIntent(1, automationStoppedLabel) != nil || p.warnings() != 1 ||
			!strings.Contains(p.warningText(), "an earlier write stays unconfirmed") || !sameSteps(before, p.load(t)) {
			t.Errorf("a label joined a pending comment: warnings = %d\n%s", p.warnings(), p.warningText())
		}
		wantCoverage(t, "after the refused label", p.load(t), store.ReviewCoverageLapsed)
	})
	t.Run("approval after a pending write", func(t *testing.T) {
		p := newPromotionLoop(t, true, 3, &fakeReviewer{})
		p.checkpoint.roundStarted(1, 3, head)
		p.checkpoint.verdictReached(1, 3, head, "codex", "m1", approve())
		p.checkpoint.commentIntent(ReviewMarkerReview, 1, "visible")
		before := p.load(t)
		p.checkpoint.approvalIntent(1, head)
		if p.warnings() != 1 || !sameSteps(before, p.load(t)) {
			t.Errorf("Ready joined a pending comment: warnings = %d\n%s", p.warnings(), p.warningText())
		}
		wantCoverage(t, "after the refused approval", p.load(t), store.ReviewCoverageLapsed)
	})
	t.Run("label twice", func(t *testing.T) {
		p := newPromotionLoop(t, false, 3, &fakeReviewer{})
		p.checkpoint.roundStarted(1, 3, head)
		first := p.checkpoint.labelIntent(1, automationStoppedLabel)
		p.checkpoint.labelAttached(context.Background(), first, nil)
		if p.checkpoint.labelIntent(1, automationStoppedLabel) != nil || p.warnings() != 1 {
			t.Errorf("the same label was recorded twice: warnings = %d", p.warnings())
		}
		if text := p.warningText(); !strings.Contains(text, "the record already names this label") || strings.Contains(text, "comment") {
			t.Errorf("the warning must name the label, not a comment:\n%s", text)
		}
		wantEffects(t, "after the repeat", p.load(t), labelEffect(1, head, store.ReviewEffectConfirmed))
	})
	t.Run("superseded head", func(t *testing.T) {
		p := newPromotionLoop(t, false, 3, &fakeReviewer{})
		p.checkpoint.roundStarted(1, 3, head)
		p.checkpoint.verdictReached(1, 3, head, "codex", "m1", approve())
		p.checkpoint.observeHead(publishedSHA(1))
		before := p.load(t)
		// Ready would go ahead without an approval record: one warning, no record.
		p.checkpoint.approvalIntent(1, head)
		if p.checkpoint.labelIntent(1, automationStoppedLabel) != nil || p.warnings() != 1 || !reflectEqualRecord(before, p.load(t)) {
			t.Errorf("a superseded head recorded something: warnings = %d", p.warnings())
		}
	})
}

func reflectEqualRecord(a, b store.ReviewRecord) bool {
	return a.Revision == b.Revision && sameSteps(a, b)
}

// sameSteps compares what the record says happened, not how often it was saved:
// a lapse rewrites the record without adding a step.
func sameSteps(a, b store.ReviewRecord) bool {
	return a.Phase == b.Phase && len(a.Effects) == len(b.Effects)
}
