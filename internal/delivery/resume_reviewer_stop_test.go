package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func reviewerStopAt(round int) func(*testing.T, string) ResumeInput {
	return reviewerStopFor(reviewerFailed, round)
}

func reviewerStopFor(reason escalationReason, round int) func(*testing.T, string) ResumeInput {
	return func(t *testing.T, head string) ResumeInput {
		in := decisionInputAt(t, store.ReviewPhaseReview, "", round, head)
		in.History.Comments = []github.PRComment{legacyComment(1, handoffMe, "Please review this change.")}
		if round > 1 {
			in.History.Comments = []github.PRComment{reviewOfHead(t, 1, round-1, decB)}
		}
		holdForAt(t, reason, head)(&in)
		return retarget(in)
	}
}

func reviewOfHead(t *testing.T, n, round int, head string) github.PRComment {
	t.Helper()
	body, err := MarkReviewBody(formatReviewComment(round, 3, "codex", "m1", head, store.ReviewVerdictRequestChanges, "missing tests", nil),
		ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: head, Round: round, Kind: ReviewMarkerReview})
	if err != nil {
		t.Fatal(err)
	}
	return legacyComment(n, handoffBy, body)
}

func verdictSavedWithoutIntent(verdict string) func(*testing.T, string) ResumeInput {
	return func(t *testing.T, head string) ResumeInput {
		in := inputAt(store.ReviewPhaseVerdict, verdict, reviewerFailed)(t, head)
		in.History.Comments[0] = legacyComment(1, handoffMe, "Please review this change.")
		in.Record.Effects = in.Record.Effects[1:]
		return in
	}
}

func newReviewerStopFixture(t *testing.T, row func(*testing.T, string) ResumeInput, results ...*runner.ReviewResult) *resumeExecutionFixture {
	t.Helper()
	f := newResumeExecutionFixture(t, row, automationStoppedLabel)
	f.work.reviewer.onCall = nil
	f.work.reviewer.results = results
	f.gh.labels = append(f.gh.labels, "keep-me")
	return f
}

func (f *resumeExecutionFixture) saveStoppedVerdict(t *testing.T) store.ReviewRecord {
	t.Helper()
	a, err := NewResumeEvidenceAuthorizer(f.cfg, github.NewClient(f.runGH), f.recs, ResumeTarget{Repo: "o/r", PR: handoffPR, Head: f.work.head})
	if err != nil {
		t.Fatal(err)
	}
	az, err := a.Authorize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	next, _, err := runResumeLocal(context.Background(), a, f.work.step, az)
	if err != nil || next.Decision.Action != ResumeActionPublishReview {
		t.Fatalf("local review = %+v, %v", next.Decision, err)
	}
	reopenLegacyRecords(t, f.authEnv)
	rec := f.record()
	b := rec.ResumeHandoff
	if rec.Phase != store.ReviewPhaseVerdict || len(rec.Effects) != 3 || rec.Effects[0].State != store.ReviewEffectAbsent ||
		b == nil || b.EscalationCommentID != "IC_2" || b.LabelEventID != "LE_1" || rec.Escalation == nil || len(f.effects) != 0 {
		t.Fatalf("saved verdict = %+v, effects = %v", rec, f.effects)
	}
	return rec
}

func (f *resumeExecutionFixture) verifyStoppedReady(t *testing.T, round, reviews, fixes int, effects ...string) {
	t.Helper()
	head := f.work.remoteHead()
	result, err := f.run(context.Background(), head)
	if err != nil {
		t.Fatal(err)
	}
	f.verifyStoppedResult(t, result, round, reviews, fixes, effects...)
}

func (f *resumeExecutionFixture) verifyStoppedResult(t *testing.T, result ResumeResult, round, reviews, fixes int, effects ...string) {
	t.Helper()
	head := f.work.remoteHead()
	if result.Target.Head != head || result.Action != ResumeActionPromote || f.gh.draft ||
		slices.Contains(f.gh.labels, automationStoppedLabel) || !slices.Contains(f.gh.labels, "keep-me") ||
		f.work.reviewer.calls != reviews || f.work.coder.calls() != fixes || !slices.Equal(f.effects, effects) {
		t.Fatalf("result = %+v, labels = %v, reviews = %d, fixes = %d, effects = %v",
			result, f.gh.labels, f.work.reviewer.calls, f.work.coder.calls(), f.effects)
	}
	if _, err := f.recs.Load(handoffPR); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("record after Ready: %v", err)
	}
	body := f.bodies[len(f.bodies)-1]
	if !strings.Contains(body, fmt.Sprintf("Automated review — round %d/3", round)) || !strings.Contains(body, head) {
		t.Fatalf("published approval = %s", body)
	}
}

func TestRunResumeReviewerStopReachesReady(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		round, final           int
		results                []*runner.ReviewResult
		wantReviews, wantFixes int
		effects                []string
	}{
		{"approval", 1, 1, []*runner.ReviewResult{approve()}, 1, 0, []string{"comment", "remove", "ready"}},
		{"approval of a later round", 2, 2, []*runner.ReviewResult{approve()}, 1, 0, []string{"comment", "remove", "ready"}},
		{"request for changes", 1, 2, []*runner.ReviewResult{requestChanges(), approve()}, 2, 1, []string{"comment", "push", "comment", "remove", "ready"}},
		{"request for changes in a later round", 2, 3, []*runner.ReviewResult{requestChanges(), approve()}, 2, 1, []string{"comment", "push", "comment", "remove", "ready"}},
	} {
		for _, stop := range []escalationReason{reviewerFailed, reviewerRejected} {
			t.Run(tc.name+"/"+stopReason(stop, tc.round, 3), func(t *testing.T) {
				f := newReviewerStopFixture(t, reviewerStopFor(stop, tc.round), tc.results...)
				f.cfg.Reviewer.MaxRounds = 3
				f.work.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) {
					rec := f.record()
					if rec.Phase != store.ReviewPhaseFix || rec.Round != tc.round || rec.Effects[0].State != store.ReviewEffectConfirmed ||
						!strings.Contains(prompt, fmt.Sprintf("%d/3", tc.round)) {
						t.Fatalf("Developer started from the wrong record: %+v", rec)
					}
					commitFix(t, dir, "resume-fix.txt")
					return fixSuccess()
				})
				result, err := f.run(context.Background(), f.work.head)
				if err != nil {
					t.Fatal(err)
				}
				f.verifyStoppedResult(t, result, tc.final, tc.wantReviews, tc.wantFixes, tc.effects...)
			})
		}
	}
}

func TestRunResumeReviewerStopKeepsVerdictLocalAtRoundLimits(t *testing.T) {
	for _, tc := range []struct {
		name           string
		maxRounds      int
		code           ResumeRefusalCode
		reviews, fixes int
		effects        []string
	}{
		{"last allowed round", 1, ResumeRefusedRounds, 1, 0, nil},
		{"second request for changes", 3, ResumeRefusedUnsettled, 2, 1, []string{"comment", "push"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewerStopFixture(t, reviewerStopAt(1), requestChanges(), requestChanges())
			f.cfg.Reviewer.MaxRounds = tc.maxRounds
			for attempt := 0; attempt < 2; attempt++ {
				_, err := f.run(context.Background(), f.work.remoteHead())
				wantAuthRefusal(t, err, tc.code)
				rec := f.record()
				if rec.Phase != store.ReviewPhaseVerdict || rec.Round != tc.reviews || rec.Verdict.Verdict != store.ReviewVerdictRequestChanges ||
					!f.gh.draft || !slices.Contains(f.gh.labels, automationStoppedLabel) || f.work.reviewer.calls != tc.reviews ||
					f.work.coder.calls() != tc.fixes || !slices.Equal(f.effects, tc.effects) {
					t.Fatalf("record = %+v, reviews = %d, fixes = %d, effects = %v", rec, f.work.reviewer.calls, f.work.coder.calls(), f.effects)
				}
				reopenLegacyRecords(t, f.authEnv)
			}
		})
	}
}

func TestRunResumeReviewerStopApprovalRestartsEveryEffect(t *testing.T) {
	f := newReviewerStopFixture(t, reviewerStopAt(1), approve())
	f.saveStoppedVerdict(t)
	f.interrupt(t, "comment", f.work.head)
	if rec := f.record(); rec.Effects[0].State != store.ReviewEffectPending || rec.LegacyPromotion != nil {
		t.Fatalf("unconfirmed approval allowed cleanup: %+v", rec)
	}
	f.interrupt(t, "remove", f.work.head)
	if rec := f.record(); rec.Effects[0].State != store.ReviewEffectConfirmed || rec.Effects[0].CommentID != "IC_3" ||
		rec.LegacyPromotion == nil || rec.LegacyPromotion.RemovalEventID != "" {
		t.Fatalf("unfinished removal = %+v", rec)
	}
	f.wantRoundPromotionPreflight(t, f.work.head, 1)
	f.interrupt(t, "ready", f.work.head)
	if p := f.record().LegacyPromotion; p == nil || p.RemovalEventID != "LE_removed" || p.ReadyAt == nil {
		t.Fatalf("unfinished Ready = %+v", p)
	}
	f.wantRoundPromotionPreflight(t, f.work.head, 1)
	f.verifyStoppedReady(t, 1, 1, 0, "comment", "remove", "ready")
}

func TestRunResumeReviewerStopFixRestartsEveryEffect(t *testing.T) {
	f := newReviewerStopFixture(t, reviewerStopAt(1), requestChanges(), approve())
	f.saveStoppedVerdict(t)
	f.interrupt(t, "comment", f.work.head)
	if rec := f.record(); rec.Effects[0].State != store.ReviewEffectPending || f.work.coder.calls() != 0 {
		t.Fatalf("unconfirmed review started the Developer: %+v", rec)
	}
	f.interrupt(t, "push", f.work.head)
	head := f.work.remoteHead()
	if rec := f.record(); rec.Phase != store.ReviewPhasePush || rec.Effects[3].State != store.ReviewEffectPending {
		t.Fatalf("unfinished push = %+v", rec)
	}
	f.interrupt(t, "comment", head)
	f.interrupt(t, "remove", head)
	f.interrupt(t, "ready", head)
	f.verifyStoppedReady(t, 2, 2, 1, "comment", "push", "comment", "remove", "ready")
}

func TestRunResumeReviewerStopHandsSuggestionsOver(t *testing.T) {
	f := newReviewerStopFixture(t, reviewerStopAt(1), &runner.ReviewResult{Verdict: runner.VerdictRequestChanges, Summary: "optional",
		Comments: []runner.ReviewComment{{File: "feature.txt", Line: 1, Severity: "suggestion", Comment: "optional"}}})
	f.saveStoppedVerdict(t)
	f.interrupt(t, "comment", f.work.head)
	f.interrupt(t, "handoff", f.work.head)
	f.assertSuggestionHandoff("comment", "handoff")
	if f.work.reviewer.calls != 1 {
		t.Fatalf("reviews = %d", f.work.reviewer.calls)
	}
}

func TestRunResumeReviewerStopNeverRepeatsAnUnprovenComment(t *testing.T) {
	f := newReviewerStopFixture(t, reviewerStopAt(1), approve())
	f.skipPost = true
	if _, err := f.run(context.Background(), f.work.head); !errors.Is(err, ErrResumeReviewCommentUnconfirmed) {
		t.Fatalf("unproven post = %v", err)
	}
	reopenLegacyRecords(t, f.authEnv)
	_, err := f.run(context.Background(), f.work.head)
	wantAuthRefusal(t, err, ResumeRefusedUnsettled)
	if f.record().Effects[0].State != store.ReviewEffectPending || f.work.reviewer.calls != 1 || !slices.Equal(f.effects, []string{"comment"}) {
		t.Fatalf("an unproven comment was repeated: %v", f.effects)
	}
}

func TestRunResumeContinuesVerdictSavedWithoutCommentIntent(t *testing.T) {
	t.Run("approval", func(t *testing.T) {
		f := newReviewerStopFixture(t, verdictSavedWithoutIntent(store.ReviewVerdictApprove))
		f.interrupt(t, "comment", f.work.head)
		f.verifyStoppedReady(t, 1, 0, 0, "comment", "remove", "ready")
	})
	t.Run("request for changes", func(t *testing.T) {
		f := newReviewerStopFixture(t, verdictSavedWithoutIntent(store.ReviewVerdictRequestChanges), approve())
		f.verifyStoppedReady(t, 2, 1, 1, "comment", "push", "comment", "remove", "ready")
	})
	t.Run("posted comment", func(t *testing.T) {
		f := newReviewerStopFixture(t, func(t *testing.T, head string) ResumeInput {
			in := verdictSavedWithoutIntent(store.ReviewVerdictApprove)(t, head)
			posted := inputAt(store.ReviewPhaseVerdict, store.ReviewVerdictApprove, "")(t, head).History.Comments[0]
			posted.ID, posted.CreatedAt = "IC_3", handoffAt.Add(2*time.Second)
			in.History.Comments = append(in.History.Comments, posted)
			return in
		})
		before := f.record()
		_, err := f.run(context.Background(), f.work.head)
		wantAuthRefusal(t, err, ResumeRefusedHandoff)
		if len(f.effects) != 0 || f.record().Revision != before.Revision {
			t.Fatalf("effects = %v, record = %+v", f.effects, f.record())
		}
	})
}

func TestRunResumeReviewerStopRespectsOtherHolds(t *testing.T) {
	later := func(g *authGH) time.Time {
		at := g.events[len(g.events)-1].CreatedAt
		return laterTime(at, g.comments[len(g.comments)-1].CreatedAt).Add(time.Second)
	}
	changes := []struct {
		name   string
		code   ResumeRefusalCode
		mutate func(*authGH)
	}{
		{"human hold", ResumeRefusedAutomationStopped, func(g *authGH) { g.labels = append(g.labels, needsHumanReviewLabel) }},
		{"label removed by hand", ResumeRefusedHandoff, func(g *authGH) {
			g.labels = slices.DeleteFunc(g.labels, func(l string) bool { return l == automationStoppedLabel })
		}},
		{"label applied again", ResumeRefusedHandoff, func(g *authGH) {
			at := later(g)
			removed := labelEvent("LE_2", automationStoppedLabel, handoffMe, at)
			removed.Removed = true
			g.events = append(g.events, removed, labelEvent("LE_3", automationStoppedLabel, handoffMe, at.Add(time.Second)))
		}},
		{"label of another account", ResumeRefusedHandoff, func(g *authGH) { g.events[0].Actor = handoffMe }},
		{"comment of a person", ResumeRefusedHandoff, func(g *authGH) {
			c := legacyComment(9, handoffMe, "Stop here.")
			c.CreatedAt = later(g)
			g.comments = append(g.comments, c)
		}},
		{"review of a person", ResumeRefusedHandoff, func(g *authGH) {
			g.promotionEvents = append(g.promotionEvents, github.PRPromotionEvent{ID: "PRR_1", Type: "PullRequestReview", Actor: handoffMe, At: later(g)})
		}},
	}
	for _, at := range []string{"stop", "verdict", "comment", "fix"} {
		for _, tc := range changes {
			t.Run(at+"/"+tc.name, func(t *testing.T) {
				f := newReviewerStopFixture(t, reviewerStopAt(1), approve())
				switch at {
				case "verdict":
					f.saveStoppedVerdict(t)
				case "comment":
					f.saveStoppedVerdict(t)
					f.interrupt(t, "comment", f.work.head)
				case "fix":
					f.work.reviewer.results = []*runner.ReviewResult{requestChanges(), approve()}
					f.pauseStoppedFix(t)
				}
				effects, before := slices.Clone(f.effects), f.record()
				reviews, fixes := f.work.reviewer.calls, f.work.coder.calls()
				f.gh.set(tc.mutate)
				_, err := f.run(context.Background(), f.work.head)
				wantAuthRefusal(t, err, tc.code)
				if !slices.Equal(f.effects, effects) || !f.gh.draft || f.record().Revision != before.Revision {
					t.Fatalf("a changed hold allowed further work: effects = %v, record = %+v", f.effects, f.record())
				}
				if f.work.reviewer.calls != reviews || f.work.coder.calls() != fixes {
					t.Fatalf("a changed hold started an agent: reviews = %d, want %d; fixes = %d, want %d",
						f.work.reviewer.calls, reviews, f.work.coder.calls(), fixes)
				}
			})
		}
	}
}

func (f *resumeExecutionFixture) pauseStoppedFix(t *testing.T) {
	t.Helper()
	fix, wait := f.work.coder.step, f.work.step.WaitProvider
	f.work.step.WaitProvider = nil
	f.work.coderDoes(func(int, string, string) (*runner.CoderResult, error) { return nil, quotaErr(time.Time{}) })
	result, err := f.run(context.Background(), f.work.head)
	if err == nil {
		t.Fatal("the quota pause finished the fix")
	}
	wantOutcome(t, result.LastStep, ResumeStepPaused, ResumeStepQuota)
	reopenLegacyRecords(t, f.authEnv)
	f.work.step.WaitProvider = wait
	f.work.coderDoes(func(_ int, prompt, dir string) (*runner.CoderResult, error) { return fix(1, prompt, dir) })
	if rec := f.record(); rec.Phase != store.ReviewPhaseFix || rec.PreservedFixRef != "" || rec.ResumeHandoff == nil ||
		f.work.coder.calls() != 1 || !slices.Equal(f.effects, []string{"comment"}) {
		t.Fatalf("paused fix = %+v, effects = %v", rec, f.effects)
	}
}

func TestRunResumeReviewerStopContinuesAfterQuotaPause(t *testing.T) {
	t.Run("review", func(t *testing.T) {
		f := newReviewerStopFixture(t, reviewerStopAt(1), nil, approve())
		f.work.reviewer.errs = []error{quotaErr(time.Time{})}
		wait := f.work.step.WaitProvider
		f.work.step.WaitProvider = nil
		result, err := f.run(context.Background(), f.work.head)
		if err == nil {
			t.Fatal("the quota pause finished the review")
		}
		wantOutcome(t, result.LastStep, ResumeStepPaused, ResumeStepQuota)
		reopenLegacyRecords(t, f.authEnv)
		f.work.step.WaitProvider = wait
		f.verifyStoppedReady(t, 1, 2, 0, "comment", "remove", "ready")
	})
	t.Run("fix", func(t *testing.T) {
		f := newReviewerStopFixture(t, reviewerStopAt(1), requestChanges(), approve())
		f.pauseStoppedFix(t)
		f.verifyStoppedReady(t, 2, 2, 2, "comment", "push", "comment", "remove", "ready")
	})
}

func TestRunResumeReviewerStopRechecksTimelineAfterQuotaWait(t *testing.T) {
	for _, tc := range []struct {
		name           string
		results        []*runner.ReviewResult
		errs           []error
		reviews, fixes int
		effects        []string
	}{
		{"review", []*runner.ReviewResult{nil, approve()}, []error{quotaErr(time.Time{})}, 1, 0, nil},
		{"fix", []*runner.ReviewResult{requestChanges(), approve()}, nil, 1, 1, []string{"comment"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewerStopFixture(t, reviewerStopAt(1), tc.results...)
			f.work.reviewer.errs = tc.errs
			f.work.coderDoes(func(call int, _, dir string) (*runner.CoderResult, error) {
				if call == 1 {
					return nil, quotaErr(time.Time{})
				}
				commitFix(t, dir, "resume-fix.txt")
				return fixSuccess()
			})
			f.work.step.WaitProvider = func(ctx context.Context, _ string) error {
				f.gh.set(func(g *authGH) {
					at := laterTime(g.events[len(g.events)-1].CreatedAt, g.comments[len(g.comments)-1].CreatedAt)
					g.promotionEvents = []github.PRPromotionEvent{{ID: "PRR_1", Type: "PullRequestReview", Actor: handoffMe, At: at.Add(time.Second)}}
				})
				return ctx.Err()
			}
			_, err := f.run(context.Background(), f.work.head)
			wantAuthRefusal(t, err, ResumeRefusedHandoff)
			if f.work.reviewer.calls != tc.reviews || f.work.coder.calls() != tc.fixes || !slices.Equal(f.effects, tc.effects) {
				t.Fatalf("reviews = %d, fixes = %d, effects = %v", f.work.reviewer.calls, f.work.coder.calls(), f.effects)
			}
		})
	}
}

func TestReviewerStopFromTheReviewLoopIsBoundWithItsVerdict(t *testing.T) {
	rl, w := newMarkedLoop(t, 3, &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{errors.New("boom")}}, successCoder())
	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v", got)
	}
	in := loopResume(t, rl, w, automationStoppedLabel)
	d, err := DecideResume(in)
	if err != nil || d.Action != ResumeActionReview || !unboundReviewerStop(in.Record, d.Handoff) {
		t.Fatalf("decision = %+v, %v, record = %+v", d, err, in.Record)
	}
	in.Record.Phase = store.ReviewPhaseVerdict
	in.Record.Verdict = &store.ReviewVerdict{Verdict: store.ReviewVerdictApprove, Provider: "codex", Model: "m1"}
	saved, err := rl.recs.Save(in.Record)
	if err != nil {
		t.Fatal(err)
	}
	in.Record = saved
	if d, err = DecideResume(in); err != nil || d.Action != ResumeActionPublishReview {
		t.Fatalf("decision for the saved verdict = %+v, %v", d, err)
	}
	bound, err := bindReviewerStop(saved, d.Handoff)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rl.recs.Save(bound); err != nil {
		t.Fatal(err)
	}
}

func TestContinuousResumeLogsTheRefusalDetail(t *testing.T) {
	f := newReviewerStopFixture(t, reviewerStopAt(1), approve())
	p := prepareReadyResume(t, f, nil)
	f.gh.set(func(g *authGH) { g.events[0].Actor = handoffMe })
	var log bytes.Buffer
	req := store.ResumeRequest{ID: "request", PR: handoffPR, ObservedSHA: f.work.head}
	if got := p.runContinuous(context.Background(), 1, req, false, f.work.step, slog.New(slog.NewTextHandler(&log, nil))); got != ResultEscalated {
		t.Fatalf("resume = %s", got)
	}
	for _, want := range []string{"resume review ended", "reason=handoff", "the hold label is not proven to be the automatic technical handoff: ",
		"the label was not added by the authenticated account"} {
		if !strings.Contains(log.String(), want) {
			t.Fatalf("log lacks %q: %s", want, &log)
		}
	}
}

func TestResumeFailureDetail(t *testing.T) {
	refusal := &ResumeRefusal{Code: ResumeRefusedHandoff, Detail: "not proven", Err: errors.New("cause")}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{refusal, "not proven: cause"},
		{fmt.Errorf("revalidate the step: %w", refusal), "revalidate the step: resume refused (handoff): not proven: cause"},
		{errors.New("GitHub is unavailable"), "GitHub is unavailable"},
	} {
		if got := ResumeFailureDetail(tc.err); got != tc.want {
			t.Errorf("detail of %v = %q, want %q", tc.err, got, tc.want)
		}
	}
}
