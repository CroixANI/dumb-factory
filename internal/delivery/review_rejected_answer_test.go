package delivery

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func approveWith(severities ...string) *runner.ReviewResult {
	res := approve()
	for _, severity := range severities {
		res.Comments = append(res.Comments, runner.ReviewComment{File: "a.go", Line: 3, Severity: severity, Comment: "private finding"})
	}
	return res
}

func unreadableAnswer() error {
	return &runner.RejectedAnswerError{Err: errors.New("no JSON object in reviewer output")}
}

func rejectedReviews(n int) *fakeReviewer {
	rev := &fakeReviewer{}
	for i := 0; i < n; i++ {
		rev.results = append(rev.results, approveWith("major"))
	}
	return rev
}

func TestReviewLoopAcceptsApprovalWithNonBlockingComments(t *testing.T) {
	for _, severities := range [][]string{{"Nit"}, {" nit ", "suggestion"}} {
		gh := &fakeGH{}
		rev := &fakeReviewer{results: []*runner.ReviewResult{approveWith(severities...)}}
		l := newTestLoop(t, 3, rev, successCoder(), gh)
		if got := l.run(context.Background()); got != reviewApproved || rev.calls != 1 || gh.readies != 1 || len(gh.labels) != 0 {
			t.Errorf("%q: outcome = %v, reviews = %d, readies = %d, labels = %v", severities, got, rev.calls, gh.readies, gh.labels)
		}
	}
}

func TestReviewLoopNeverAcceptsApprovalWithBlockingComment(t *testing.T) {
	for _, severity := range []string{"critical", "major", "minor", "blocker", "high", "Important"} {
		gh := &fakeGH{}
		rev := &fakeReviewer{results: []*runner.ReviewResult{approveWith("Nit", severity), approveWith(severity)}}
		l := newTestLoop(t, 3, rev, successCoder(), gh)
		if got := l.run(context.Background()); got != reviewEscalated || rev.calls != 2 || gh.readies != 0 || l.escalation != reviewerRejected {
			t.Errorf("%s: outcome = %v, reviews = %d, readies = %d, reason = %q", severity, got, rev.calls, gh.readies, l.escalation)
		}
	}
}

func TestReviewLoopRepeatsARejectedAnswerOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		results []*runner.ReviewResult
		errs    []error
		outcome reviewOutcome
		reason  escalationReason
		calls   int
		waits   int
	}{
		{"contradictory, then accepted", []*runner.ReviewResult{approveWith("major"), approve()}, nil, reviewApproved, "", 2, 0},
		{"unreadable, then accepted", []*runner.ReviewResult{nil, approve()}, []error{unreadableAnswer()}, reviewApproved, "", 2, 0},
		{"rejected twice", []*runner.ReviewResult{nil, approveWith("major")}, []error{unreadableAnswer()}, reviewEscalated, reviewerRejected, 2, 0},
		{"accepted after a quota pause", []*runner.ReviewResult{nil, nil, approve()}, []error{unreadableAnswer(), reviewQuota()}, reviewApproved, "", 3, 1},
		{"rejected again after a quota pause", []*runner.ReviewResult{nil, nil, approveWith("major")}, []error{unreadableAnswer(), reviewQuota()}, reviewEscalated, reviewerRejected, 3, 1},
		{"rejected after an earlier quota pause", []*runner.ReviewResult{nil, nil, approve()}, []error{reviewQuota(), unreadableAnswer()}, reviewApproved, "", 3, 1},
		{"another failure in the new attempt", nil, []error{unreadableAnswer(), errors.New("boom")}, reviewEscalated, reviewerFailed, 2, 0},
		{"timeout", nil, []error{context.DeadlineExceeded}, reviewEscalated, reviewerFailed, 1, 0},
		{"start failure", nil, []error{&runner.NotStartedError{Err: errors.New("not found")}}, reviewEscalated, reviewerFailed, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{}
			rev := &fakeReviewer{results: tc.results, errs: tc.errs}
			l := newTestLoop(t, 1, rev, successCoder(), gh)
			waits := enablePause(l, openDraftAt(publishedSHA(0)))
			var log strings.Builder
			l.logger = slog.New(slog.NewTextHandler(&log, nil))
			if got := l.run(context.Background()); got != tc.outcome || l.escalation != tc.reason {
				t.Fatalf("outcome = %v, reason = %q, want %v, %q", got, l.escalation, tc.outcome, tc.reason)
			}
			if rev.calls != tc.calls || len(*waits) != tc.waits || len(gh.comments) != 1 {
				t.Fatalf("reviews = %d, waits = %v, comments = %q", rev.calls, *waits, gh.comments)
			}
			for _, prompt := range rev.prompts {
				if !strings.Contains(prompt, "Review round 1/1") {
					t.Errorf("an attempt left its round: %q", prompt)
				}
			}
			if tc.outcome == reviewApproved {
				if gh.readies != 1 || len(gh.labels) != 0 || !strings.Contains(gh.comments[0], "round 1/1") {
					t.Fatalf("readies = %d, labels = %v, comments = %q", gh.readies, gh.labels, gh.comments)
				}
				return
			}
			if gh.readies != 0 || len(gh.labels) != 1 || gh.labels[0] != automationStoppedLabel ||
				!strings.Contains(gh.comments[0], string(tc.reason)) || strings.Contains(gh.comments[0], "private finding") {
				t.Fatalf("readies = %d, labels = %v, comments = %q", gh.readies, gh.labels, gh.comments)
			}
			if !strings.Contains(log.String(), "reason=\""+string(tc.reason)) {
				t.Errorf("the log does not name the reason: %s", &log)
			}
		})
	}
}

func TestReviewLoopRejectedAnswerWithoutQuotaWaitPauses(t *testing.T) {
	gh := &fakeGH{}
	rev := &fakeReviewer{errs: []error{unreadableAnswer(), reviewQuota()}}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	if got := l.run(context.Background()); got != reviewPaused || rev.calls != 2 || len(gh.comments) != 0 || len(gh.labels) != 0 {
		t.Fatalf("outcome = %v, reviews = %d, comments = %q, labels = %v", got, rev.calls, gh.comments, gh.labels)
	}
}

func TestReviewLoopChecksThePRBeforeTheNewAttempt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		snap   github.PRSnapshot
		want   reviewOutcome
		reason escalationReason
	}{
		{"merged", snap("UNKNOWN", "MERGED", publishedSHA(0)), reviewMerged, ""},
		{"closed", snap("UNKNOWN", "CLOSED", publishedSHA(0)), reviewClosed, ""},
		{"head changed", draftSnapshot(publishedSHA(5)), reviewEscalated, headChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{}
			rev := &fakeReviewer{errs: []error{unreadableAnswer()}}
			l := newTestLoop(t, 3, rev, successCoder(), gh)
			l.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
				if rev.calls == 0 {
					return gh.snapshot(ctx, repo, prURL)
				}
				return tc.snap, nil
			}
			if got := l.run(context.Background()); got != tc.want || rev.calls != 1 || l.escalation != tc.reason {
				t.Fatalf("outcome = %v, reviews = %d, reason = %q", got, rev.calls, l.escalation)
			}
		})
	}
}

func TestDrainRejectedAnswerLeavesTheReviewResumable(t *testing.T) {
	rev := rejectedReviews(2)
	d := newDrainLoop(t, 3, rev, successCoder())
	rev.onCall = stopOnReview(d.c)
	d.run(t, reviewCanceled)
	if rev.calls != 1 || len(d.w.posts) != 0 || len(d.gh.labels) != 0 || d.gh.readies != 0 {
		t.Fatalf("reviews = %d, posts = %d, labels = %v, readies = %d", rev.calls, len(d.w.posts), d.gh.labels, d.gh.readies)
	}
	d.requireLog(t, "the review has no accepted answer; run resume --pr to repeat it")
	dec, rec, err := d.decide(t)
	if err != nil || dec.Action != ResumeActionReview || dec.Round != 1 || rec.Phase != store.ReviewPhaseReview {
		t.Fatalf("decision = %+v, %v, record = %+v", dec, err, rec)
	}
}

func TestDrainDuringTheNewAttemptDeliversItsAnswer(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approveWith("major"), approve()}}
	d := newDrainLoop(t, 3, rev, successCoder())
	rev.onCall = func() {
		if rev.calls == 2 {
			d.c.Stop()
		}
	}
	d.run(t, reviewApproved)
	if rev.calls != 2 || d.gh.readies != 1 {
		t.Fatalf("reviews = %d, readies = %d", rev.calls, d.gh.readies)
	}
}

func TestRejectedAnswerStopFromTheReviewLoopResumesTheReview(t *testing.T) {
	rl, w := newMarkedLoop(t, 3, rejectedReviews(2), successCoder())
	if got := rl.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v", got)
	}
	in := loopResume(t, rl, w, automationStoppedLabel)
	d, err := DecideResume(in)
	if err != nil || d.Action != ResumeActionReview || d.Round != 1 || !unboundReviewerStop(in.Record, d.Handoff) {
		t.Fatalf("decision = %+v, %v, record = %+v", d, err, in.Record)
	}
}
