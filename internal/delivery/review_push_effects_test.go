package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const pushWarningReasonLeak = "git push origin"

// pushProbe stands in for git.PushBranch on the fake GitHub: like the real one
// it refuses a pinned head that is not the local one, and it reports what it
// was asked to push.
type pushProbe struct {
	gh       *fakeGH
	expected []string
	// before runs first, with the 1-based call number.
	before func(call int)
	// after may replace the result of a push that was applied or refused.
	after func(call int, head string, err error) (string, error)
}

func (p *pushProbe) push(ctx context.Context, repo, workDir, branch, expected string, l *slog.Logger) (string, error) {
	p.expected = append(p.expected, expected)
	call := len(p.expected)
	if p.before != nil {
		p.before(call)
	}
	p.gh.mu.Lock()
	local := p.gh.fixHead
	if local == "" {
		local = p.gh.publishedHead()
	}
	p.gh.mu.Unlock()
	var head string
	var err error
	if expected != "" && !strings.EqualFold(local, expected) {
		err = fmt.Errorf("refusing to push %q: expected head %s, found %s", branch, expected, local)
	} else {
		head, err = p.gh.push(ctx, repo, workDir, branch, expected, l)
	}
	if p.after != nil {
		return p.after(call, head, err)
	}
	return head, err
}

func probePushes(rl *recordedLoop, gh *fakeGH) *pushProbe {
	p := &pushProbe{gh: gh}
	rl.push = p.push
	return p
}

func pushEffect(round int, head, fix string, state store.ReviewEffectState) store.ReviewEffect {
	return store.ReviewEffect{Key: "push:" + head + ":" + fix, Kind: store.ReviewEffectPush, State: state, Round: round, HeadSHA: head, Target: fix}
}

func wantPhase(t *testing.T, when string, rec store.ReviewRecord, phase store.ReviewPhase, round int, head, fix string) {
	t.Helper()
	if rec.Phase != phase || rec.Round != round || rec.HeadSHA != head || rec.FixSHA != fix || !rec.Interim || rec.ReplayEligible() {
		t.Errorf("%s: phase=%s round=%d head=%s fix=%s interim=%v; want %s %d %s %s, interim and never replayable",
			when, rec.Phase, rec.Round, rec.HeadSHA, rec.FixSHA, rec.Interim, phase, round, head, fix)
	}
}

// TestReviewFixIsRecordedAroundDeveloperAndPush follows one fix: its start is
// stored before the Developer runs, the verified local commit and the pending
// push before git push, the confirmation after the exact success, and the next
// round starts clean. The round's confirmed review comment stays in every
// record, and the push is pinned to the recorded commit.
func TestReviewFixIsRecordedAroundDeveloperAndPush(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	coder := successCoder()
	rl, w := newMarkedLoop(t, 3, rev, coder)
	probe := probePushes(rl, w.gh)
	var atFix, atPush, atRoundTwo store.ReviewRecord
	coder.onCall = func() { atFix = rl.load(t) }
	probe.before = func(int) { atPush = rl.load(t) }
	rev.onCall = func() {
		if rev.calls == 2 {
			atRoundTwo = rl.load(t)
		}
	}

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	head, fix := publishedSHA(0), publishedSHA(1)
	comment := commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1")

	wantPhase(t, "before the Developer", atFix, store.ReviewPhaseFix, 1, head, "")
	wantEffects(t, "before the Developer", atFix, comment)
	if atFix.Verdict == nil || atFix.Verdict.Verdict != store.ReviewVerdictRequestChanges {
		t.Errorf("fix start lost the verdict: %+v", atFix.Verdict)
	}
	wantPhase(t, "before git push", atPush, store.ReviewPhasePush, 1, head, fix)
	wantEffects(t, "before git push", atPush, comment, pushEffect(1, head, fix, store.ReviewEffectPending))
	if atPush.Revision != atFix.Revision+1 {
		t.Errorf("push intent revision = %d, want %d", atPush.Revision, atFix.Revision+1)
	}
	if len(probe.expected) != 1 || probe.expected[0] != fix {
		t.Errorf("push pinned to %q, want the recorded %q", probe.expected, fix)
	}
	wantPhase(t, "start of round 2", atRoundTwo, store.ReviewPhaseReview, 2, fix, "")
	wantEffects(t, "start of round 2", atRoundTwo)
	if atRoundTwo.Revision != atPush.Revision+2 {
		t.Errorf("round 2 revision = %d: the push confirmation was not saved before it", atRoundTwo.Revision)
	}
	if rl.warnings() != 0 || len(w.gh.pushes) != 1 {
		t.Errorf("warnings = %d, pushes = %v:\n%s", rl.warnings(), w.gh.pushes, logText(rl.logs))
	}
	rl.assertRetired(t)
}

// TestReviewFixTracksNothingAndReadsNothingExtraWithoutCheckpoint compares a
// loop without a checkpoint with one that has it: the plain loop makes no extra
// local read and pushes unpinned, as before; the recorded one adds exactly one
// local read of the fix commit and pins the push to it.
func TestReviewFixTracksNothingAndReadsNothingExtraWithoutCheckpoint(t *testing.T) {
	results := func() []*runner.ReviewResult { return []*runner.ReviewResult{requestChanges(), approve()} }

	plainGH := &fakeGH{}
	plain := newTestLoop(t, 3, &fakeReviewer{results: results()}, successCoder(), plainGH)
	plainProbe := &pushProbe{gh: plainGH}
	plain.push = plainProbe.push
	if got := plain.run(context.Background()); got != reviewApproved {
		t.Fatalf("plain outcome = %v", got)
	}

	recGH := &fakeGH{}
	rec := newRecordedLoop(t, 3, &fakeReviewer{results: results()}, successCoder(), recGH)
	recProbe := probePushes(rec, recGH)
	if got := rec.run(context.Background()); got != reviewApproved {
		t.Fatalf("recorded outcome = %v", got)
	}

	if len(plainProbe.expected) != 1 || plainProbe.expected[0] != "" {
		t.Errorf("a loop without a checkpoint pushed with %q, want the unpinned push of before", plainProbe.expected)
	}
	if len(recProbe.expected) != 1 || recProbe.expected[0] != publishedSHA(1) {
		t.Errorf("a recorded loop pushed with %q, want %q", recProbe.expected, publishedSHA(1))
	}
	if recGH.verifies != plainGH.verifies+1 {
		t.Errorf("local checkout reads = %d recorded, %d plain; want exactly one extra for the fix commit", recGH.verifies, plainGH.verifies)
	}
	plainLog := strings.Join(plainGH.actionLog, ",")
	if got := strings.Replace(strings.Join(recGH.actionLog, ","), "verify,push", "push", 1); got != plainLog {
		t.Errorf("writes and reads differ beyond the one extra read:\nplain:    %s\nrecorded: %s", plainLog, strings.Join(recGH.actionLog, ","))
	}
}

// TestReviewFixPushRefusedWhenLocalHeadChanged moves the checkout between the
// stored intent and the push. The pinned push refuses, is not repeated, and the
// pending intent stays as evidence; the escalation is posted plain.
func TestReviewFixPushRefusedWhenLocalHeadChanged(t *testing.T) {
	rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder())
	probe := probePushes(rl, w.gh)
	probe.before = func(int) {
		w.gh.mu.Lock()
		w.gh.fixHead = publishedSHA(7) // a person committed on top of the fix
		w.gh.mu.Unlock()
	}

	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	if rl.escalation != pushFailed || len(probe.expected) != 1 || len(w.gh.pushes) != 0 {
		t.Errorf("escalation = %q, push calls = %v, applied = %v; want one refused push", rl.escalation, probe.expected, w.gh.pushes)
	}
	rec := rl.load(t)
	wantPhase(t, "after the refused push", rec, store.ReviewPhasePush, 1, publishedSHA(0), publishedSHA(1))
	wantEffects(t, "after the refused push",
		rec, commentEffect(t, roundMarker(ReviewMarkerReview, 1, 0), store.ReviewEffectConfirmed, "IC_1"), pushEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectPending))
	last := w.posts[len(w.posts)-1]
	if strings.Contains(last, "dumb-factory:review-effect") || !strings.Contains(last, "automation stopped") {
		t.Errorf("the escalation after the unconfirmed push must be posted plain: %q", last)
	}
	if rl.warnings() != 1 || !strings.Contains(logText(rl.logs), reasonPushFailed) || strings.Contains(logText(rl.logs), pushWarningReasonLeak) {
		t.Errorf("want one sanitized warning with reason %q:\n%s", reasonPushFailed, logText(rl.logs))
	}
	if w.evidenceReads != 1 || w.historyReads != 1 {
		t.Errorf("reads = %d/%d; want only the review comment's pair", w.evidenceReads, w.historyReads)
	}
}

// TestReviewFixUnresolvedPushErrorStaysPendingAndIsNeverRepeated lets the push
// land and then return an error that PushBranch did not resolve (a push it
// reconciles itself returns the commit and confirms instead). The outcome is
// ambiguous: the push is not repeated, the intent stays pending, and nothing
// after it is recorded.
func TestReviewFixUnresolvedPushErrorStaysPendingAndIsNeverRepeated(t *testing.T) {
	rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}, successCoder())
	probe := probePushes(rl, w.gh)
	probe.after = func(_ int, _ string, err error) (string, error) {
		if err != nil {
			t.Errorf("push refused: %v", err)
		}
		return "", errors.New("git push origin feat/issue-7-x: connection reset")
	}

	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	if rl.escalation != pushFailed || len(probe.expected) != 1 || len(w.gh.pushes) != 1 {
		t.Errorf("escalation = %q, push calls = %v, applied = %v; want one push and the ordinary push failure", rl.escalation, probe.expected, w.gh.pushes)
	}
	rec := rl.load(t)
	wantPhase(t, "after the unresolved push error", rec, store.ReviewPhasePush, 1, publishedSHA(0), publishedSHA(1))
	if got := rec.Effects[len(rec.Effects)-1]; got != pushEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectPending) {
		t.Errorf("push effect = %+v, want it pending", got)
	}
	if rl.warnings() != 1 || !strings.Contains(logText(rl.logs), reasonPushFailed) {
		t.Errorf("warnings = %d:\n%s", rl.warnings(), logText(rl.logs))
	}
}

// TestReviewFixPushThatNamesAnotherCommitStaysPending accepts a push result
// only when it names the recorded commit: anything else is not a verified
// success, so the effect stays pending and recording stops. The review itself
// continues as it did before.
func TestReviewFixPushThatNamesAnotherCommitStaysPending(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	rl, w := newMarkedLoop(t, 3, rev, successCoder())
	probe := probePushes(rl, w.gh)
	other := publishedSHA(5)
	probe.after = func(int, string, error) (string, error) {
		w.gh.mu.Lock()
		w.gh.remoteHead = other
		w.gh.fixHead = ""
		w.gh.mu.Unlock()
		return other, nil
	}
	var atRoundTwo store.ReviewRecord
	rev.onCall = func() {
		if rev.calls == 2 {
			atRoundTwo = rl.load(t)
		}
	}

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v, want approved", got)
	}
	wantPhase(t, "round 2", atRoundTwo, store.ReviewPhasePush, 1, publishedSHA(0), publishedSHA(1))
	if got := atRoundTwo.Effects[len(atRoundTwo.Effects)-1]; got.State != store.ReviewEffectPending {
		t.Errorf("push effect = %+v, want it pending", got)
	}
	if rl.warnings() != 1 || !strings.Contains(logText(rl.logs), reasonPushResult) {
		t.Errorf("warnings = %d:\n%s", rl.warnings(), logText(rl.logs))
	}
}

// TestReviewFixWithoutNewCommitRecordsNoPush covers a Developer that reports
// success without committing: nothing can be pending, the push refuses as it
// always did, and the fix start stays as the last record.
func TestReviewFixWithoutNewCommitRecordsNoPush(t *testing.T) {
	gh := &fakeGH{}
	rl := newRecordedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
	rl.newCoder = func(int) runner.Coder { return successCoder() } // no local commit
	probe := probePushes(rl, gh)
	probe.after = func(int, string, error) (string, error) {
		return "", errors.New("branch has no new commits ahead of origin")
	}

	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	if len(probe.expected) != 1 || probe.expected[0] != "" || rl.escalation != pushFailed {
		t.Errorf("push calls = %q, escalation = %q; want the ordinary unpinned refusal", probe.expected, rl.escalation)
	}
	rec := rl.load(t)
	wantPhase(t, "after the refusal", rec, store.ReviewPhaseFix, 1, publishedSHA(0), "")
	wantEffects(t, "after the refusal", rec)
	if rl.warnings() != 1 || !strings.Contains(logText(rl.logs), reasonNoFixCommit) {
		t.Errorf("warnings = %d:\n%s", rl.warnings(), logText(rl.logs))
	}
}

// TestReviewFixPushStorageFailuresNeverChangeTheReview injects a lost record
// store at the fix start, at the push intent and at the confirmation. The
// review ends as without records, every failure warns once, the push is made at
// most once and no later record is written.
func TestReviewFixPushStorageFailuresNeverChangeTheReview(t *testing.T) {
	const lockLost = "the repository ownership lock is no longer held"
	for _, tc := range []struct {
		name       string
		inject     func(t *testing.T, rl *recordedLoop, coder *fakeCoder, probe *pushProbe)
		wantPinned string // expected head of the push
		wantReads  int    // extra local reads of the fix commit
	}{
		{
			name: "fix start cannot be saved",
			inject: func(t *testing.T, rl *recordedLoop, _ *fakeCoder, _ *pushProbe) {
				post := rl.comment
				rl.comment = func(ctx context.Context, repo, prURL, body string) error {
					err := post(ctx, repo, prURL, body)
					if err := rl.lock.Release(); err != nil {
						t.Fatal(err)
					}
					return err
				}
			},
			wantPinned: "", wantReads: 0,
		},
		{
			name: "push intent cannot be saved",
			inject: func(t *testing.T, rl *recordedLoop, coder *fakeCoder, _ *pushProbe) {
				coder.onCall = func() {
					if err := rl.lock.Release(); err != nil {
						t.Fatal(err)
					}
				}
			},
			wantPinned: publishedSHA(1), wantReads: 1,
		},
		{
			name: "confirmation cannot be saved",
			inject: func(t *testing.T, rl *recordedLoop, _ *fakeCoder, probe *pushProbe) {
				probe.after = func(_ int, head string, err error) (string, error) {
					if err := rl.lock.Release(); err != nil {
						t.Fatal(err)
					}
					return head, err
				}
			},
			wantPinned: publishedSHA(1), wantReads: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{}
			coder := successCoder()
			rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
			rl := newRecordedLoop(t, 3, rev, coder, gh)
			probe := probePushes(rl, gh)
			tc.inject(t, rl, coder, probe)
			baselineGH := &fakeGH{}
			baseline := newTestLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}, successCoder(), baselineGH)
			if got := baseline.run(context.Background()); got != reviewApproved {
				t.Fatalf("baseline outcome = %v", got)
			}

			if got := rl.run(context.Background()); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved: storage must not change the result", got)
			}
			if len(probe.expected) != 1 || probe.expected[0] != tc.wantPinned || len(gh.pushes) != 1 {
				t.Errorf("push calls = %q, applied = %v; want one push pinned to %q", probe.expected, gh.pushes, tc.wantPinned)
			}
			if gh.verifies != baselineGH.verifies+tc.wantReads {
				t.Errorf("local reads = %d, want %d", gh.verifies, baselineGH.verifies+tc.wantReads)
			}
			if gh.readies != 1 || len(gh.comments) != len(baselineGH.comments) {
				t.Errorf("readies = %d, comments = %d (baseline %d)", gh.readies, len(gh.comments), len(baselineGH.comments))
			}
			if rl.warnings() != 1 || !strings.Contains(logText(rl.logs), lockLost) {
				t.Errorf("warnings = %d:\n%s", rl.warnings(), logText(rl.logs))
			}
		})
	}
}

// TestReviewFixCancellationKeepsEvidenceAndStaysQuiet cancels during the
// Developer and during the push. Both end as canceled, make no further push, and
// report no warning; the push canceled in flight leaves its intent pending.
func TestReviewFixCancellationKeepsEvidenceAndStaysQuiet(t *testing.T) {
	t.Run("during the Developer", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		coder := successCoder()
		gh := &fakeGH{}
		rl := newRecordedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, coder, gh)
		probe := probePushes(rl, gh)
		coder.onCall = cancel

		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		wantPhase(t, "after cancellation", rl.load(t), store.ReviewPhaseFix, 1, publishedSHA(0), "")
		if len(probe.expected) != 0 || rl.warnings() != 0 {
			t.Errorf("push calls = %q, warnings = %d", probe.expected, rl.warnings())
		}
	})
	t.Run("during the push", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gh := &fakeGH{}
		rl := newRecordedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}, successCoder(), gh)
		probe := probePushes(rl, gh)
		probe.after = func(int, string, error) (string, error) {
			cancel()
			return "", ctx.Err()
		}

		if got := rl.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		rec := rl.load(t)
		wantPhase(t, "after cancellation", rec, store.ReviewPhasePush, 1, publishedSHA(0), publishedSHA(1))
		wantEffects(t, "after cancellation", rec, pushEffect(1, publishedSHA(0), publishedSHA(1), store.ReviewEffectPending))
		if len(probe.expected) != 1 || rl.warnings() != 0 {
			t.Errorf("push calls = %q, warnings = %d:\n%s", probe.expected, rl.warnings(), logText(rl.logs))
		}
	})
}

// TestReviewFixQuotaPauseRecordsTheFixStartOnce interrupts the Developer by a
// provider quota: the fix start stored before the first call is the only one,
// and the resumed call and the push continue from it.
func TestReviewFixQuotaPauseRecordsTheFixStartOnce(t *testing.T) {
	gh := &fakeGH{}
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), approve()}}
	rl := newRecordedLoop(t, 3, rev, successCoder(), gh)
	var seen []store.ReviewRecord
	inner := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		seen = append(seen, rl.load(t))
		if n == 1 {
			return nil, quotaErr(time.Time{})
		}
		return fixDone()
	}}
	rl.newCoder = func(int) runner.Coder { return fixCoder{inner: inner, gh: gh} }
	enablePause(rl.reviewLoop, &pausedPR{snap: func(int) (github.PRSnapshot, error) { return draftSnapshot(gh.publishedHead()), nil }})
	rl.waitProvider = func(ctx context.Context, _ string) error { return ctx.Err() }
	probe := probePushes(rl, gh)

	if got := rl.run(context.Background()); got != reviewApproved {
		t.Fatalf("outcome = %v (%s), want approved", got, rl.escalation)
	}
	if len(seen) != 2 || seen[0].Revision != seen[1].Revision {
		t.Fatalf("records at the two Developer calls = %+v; want the same fix start", seen)
	}
	wantPhase(t, "at the resumed call", seen[1], store.ReviewPhaseFix, 1, publishedSHA(0), "")
	if len(probe.expected) != 1 || probe.expected[0] != publishedSHA(1) || rl.warnings() != 0 {
		t.Errorf("push calls = %q, warnings = %d", probe.expected, rl.warnings())
	}
}
