package delivery

import (
	"context"
	"strings"
	"testing"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func TestSuggestionOnlyDecision(t *testing.T) {
	for _, tc := range []struct {
		name, verdict string
		severities    []string
		want          bool
	}{
		{"normalized", runner.VerdictRequestChanges, []string{" Suggestion ", "SUGGESTION"}, true},
		{"mixed", runner.VerdictRequestChanges, []string{"suggestion", "minor"}, false},
		{"unknown", runner.VerdictRequestChanges, []string{"suggestion", "unknown"}, false},
		{"empty", runner.VerdictRequestChanges, nil, false},
		{"approval", runner.VerdictApprove, []string{"suggestion"}, false},
		{"approval blocker", runner.VerdictApprove, []string{"minor"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &runner.ReviewResult{Verdict: tc.verdict}
			for _, severity := range tc.severities {
				r.Comments = append(r.Comments, runner.ReviewComment{Severity: severity})
			}
			if got := suggestionOnlyRequest(r); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSuggestionOnlyReviewHandoff(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{{Verdict: runner.VerdictRequestChanges, Summary: "optional", Comments: []runner.ReviewComment{{Severity: " Suggestion ", Comment: "optional"}}}}}
	coder := successCoder()
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, coder, gh)
	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v", got)
	}
	if coder.calls != 0 || len(gh.pushes) != 0 || gh.readies != 0 {
		t.Fatalf("coder=%d pushes=%d readies=%d", coder.calls, len(gh.pushes), gh.readies)
	}
	if len(gh.comments) != 2 || !strings.Contains(gh.comments[1], string(suggestionOnlyVerdict)) {
		t.Fatalf("comments = %q", gh.comments)
	}
}

func TestSuggestionOnlyResumeRefused(t *testing.T) {
	in := decisionInput(t, store.ReviewPhaseVerdict, store.ReviewVerdictRequestChanges, 1)
	in.Record.Verdict.Findings[0].Severity = " Suggestion "
	m := ReviewMarker{Repo: "o/r", PR: handoffPR, HeadSHA: decA, Round: 1, Kind: ReviewMarkerReview}
	body, err := MarkReviewBody(formatReviewComment(1, 3, "codex", "m1", decA, in.Record.Verdict.Verdict, in.Record.Verdict.Summary, reviewResult(in.Record.Verdict).Comments), m)
	if err != nil {
		t.Fatal(err)
	}
	in.History.Comments[0] = legacyComment(1, handoffBy, body)
	if _, err := DecideResume(in); err == nil || !strings.Contains(err.Error(), string(suggestionOnlyVerdict)) {
		t.Fatalf("error = %v", err)
	}
}
