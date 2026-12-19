package delivery

import (
	"context"
	"errors"
	"testing"

	"dumb-factory/internal/runner"
)

// TestReviewLoopHandoffClassification checks that only a round-limit
// escalation with every GitHub write succeeding is a normal handoff.
func TestReviewLoopHandoffClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		rev  *fakeReviewer
		gh   *fakeGH
		want bool
	}{
		{"round limit", &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}, &fakeGH{}, true},
		{"round limit with label failure", &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}, &fakeGH{labelErr: errors.New("label failed")}, false},
		{"reviewer failure", &fakeReviewer{errs: []error{errors.New("boom")}}, &fakeGH{}, false},
		{"ready failure", &fakeReviewer{results: []*runner.ReviewResult{approve()}}, &fakeGH{readyErr: errors.New("ready failed")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newTestLoop(t, 2, tc.rev, successCoder(), tc.gh)
			if got := l.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			if got := l.handedOff(); got != tc.want {
				t.Errorf("handedOff = %v, want %v (reason %q)", got, tc.want, l.escalation)
			}
		})
	}
}
