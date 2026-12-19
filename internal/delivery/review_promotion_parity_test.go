package delivery

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// promotionCase scripts one ordinary review that reaches promotion (Ready) or
// the technical handoff (note and automation-stopped label). The same script
// runs without a checkpoint, with one that has no comment reads and with one
// that marks and confirms its comments, so the writes and reads of the three
// can be compared one by one.
type promotionCase struct {
	name      string
	maxRounds int
	results   func() []*runner.ReviewResult
	want      reviewOutcome
	// labels and readies are the label and Ready writes the review attempts.
	labels, readies int
	// setup customizes the loop on top of the shared fake GitHub and returns
	// the context the review runs in.
	setup func(t *testing.T, gh *fakeGH, l *reviewLoop) (context.Context, context.CancelFunc)
}

func approveOnce() []*runner.ReviewResult { return []*runner.ReviewResult{approve()} }

func exhaustedOnce() []*runner.ReviewResult { return []*runner.ReviewResult{requestChanges()} }

func withReadyRace(race func(gh *fakeGH) *readyRace) func(*testing.T, *fakeGH, *reviewLoop) (context.Context, context.CancelFunc) {
	return func(_ *testing.T, gh *fakeGH, l *reviewLoop) (context.Context, context.CancelFunc) {
		r := race(gh)
		l.ready = r.ready
		l.snapshot = r.snapshot
		return context.WithCancel(context.Background())
	}
}

func promotionCases() []promotionCase {
	lost := errors.New("private-marker: connection reset")
	return []promotionCase{
		{"approved", 3, approveOnce, reviewApproved, 0, 1, nil},
		{"Ready applied then response lost", 3, approveOnce, reviewApproved, 0, 1,
			withReadyRace(func(gh *fakeGH) *readyRace { return newReadyRace(gh, true, lost) })},
		{"Ready rejected", 3, approveOnce, reviewEscalated, 1, 1,
			withReadyRace(func(gh *fakeGH) *readyRace { return newReadyRace(gh, false, lost) })},
		{"Ready unproven by an unreadable PR", 3, approveOnce, reviewEscalated, 0, 1,
			withReadyRace(func(gh *fakeGH) *readyRace {
				r := newReadyRace(gh, true, lost)
				r.readErr = map[int]error{1: errors.New("gh pr view: timeout"), 2: errors.New("gh pr view: timeout"), 3: errors.New("gh pr view: timeout")}
				return r
			})},
		{"Ready unproven by a moved head", 3, approveOnce, reviewEscalated, 0, 1,
			withReadyRace(func(gh *fakeGH) *readyRace {
				r := newReadyRace(gh, true, lost)
				r.afterWrite = func(_ int, s *github.PRSnapshot) { s.HeadSHA = publishedSHA(3) }
				return r
			})},
		{"merged during Ready", 3, approveOnce, reviewMerged, 0, 1,
			withReadyRace(func(gh *fakeGH) *readyRace {
				r := newReadyRace(gh, true, lost)
				r.afterWrite = func(_ int, s *github.PRSnapshot) { s.State = "MERGED" }
				return r
			})},
		{"closed during Ready", 3, approveOnce, reviewClosed, 0, 1,
			withReadyRace(func(gh *fakeGH) *readyRace {
				r := newReadyRace(gh, true, lost)
				r.afterWrite = func(_ int, s *github.PRSnapshot) { s.State = "CLOSED" }
				return r
			})},
		{"canceled during Ready", 3, approveOnce, reviewCanceled, 0, 1,
			func(_ *testing.T, gh *fakeGH, l *reviewLoop) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				r := newReadyRace(gh, true, context.Canceled)
				r.onWrite = cancel
				l.ready = r.ready
				l.snapshot = r.snapshot
				return ctx, cancel
			}},
		{"handoff label attached", 1, exhaustedOnce, reviewEscalated, 1, 0, nil},
		{"handoff label write fails", 1, exhaustedOnce, reviewEscalated, 1, 0,
			func(_ *testing.T, gh *fakeGH, _ *reviewLoop) (context.Context, context.CancelFunc) {
				gh.labelErr = errors.New("gh pr edit: HTTP 502")
				return context.WithCancel(context.Background())
			}},
		{"handoff label refused by the guard", 1, exhaustedOnce, reviewEscalated, 0, 0,
			func(_ *testing.T, _ *fakeGH, l *reviewLoop) (context.Context, context.CancelFunc) {
				holdAfterNote(l)
				return context.WithCancel(context.Background())
			}},
		{"canceled during the handoff label", 1, exhaustedOnce, reviewCanceled, 1, 0,
			func(_ *testing.T, gh *fakeGH, l *reviewLoop) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				l.addLabel = func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error {
					if err := guard(ctx); err != nil {
						return err
					}
					_ = gh.addLabel(ctx, repo, prURL, label)
					cancel()
					return context.Canceled
				}
				return ctx, cancel
			}},
	}
}

// holdAfterNote makes a human hold appear on the PR once the escalation note
// was posted, so the escalation guard refuses the label.
func holdAfterNote(l *reviewLoop) {
	post := l.comment
	held := false
	l.comment = func(ctx context.Context, repo, prURL, body string) error {
		err := post(ctx, repo, prURL, body)
		if strings.Contains(body, "automation stopped") {
			held = true
		}
		return err
	}
	read := l.snapshot
	l.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
		s, err := read(ctx, repo, prURL)
		if held {
			s.Labels = []string{needsHumanReviewLabel}
		}
		return s, err
	}
}

// promotionTrace is everything a review did to the fake GitHub and the fake
// checkout, in order, and how it ended.
type promotionTrace struct {
	outcome  reviewOutcome
	actions  []string
	comments int
	labels   []string
	readies  int
	failed   bool
}

func tracePromotion(outcome reviewOutcome, gh *fakeGH, failed bool) promotionTrace {
	gh.mu.Lock()
	defer gh.mu.Unlock()
	return promotionTrace{
		outcome:  outcome,
		actions:  append([]string(nil), gh.actionLog...),
		comments: len(gh.comments),
		labels:   append([]string(nil), gh.labels...),
		readies:  gh.readies,
		failed:   failed,
	}
}

// runPromotion runs tc without a checkpoint ("plain"), with one that has no
// comment reads ("records") or with one that marks and confirms comments
// ("marked").
func runPromotion(t *testing.T, tc promotionCase, mode string) promotionTrace {
	t.Helper()
	gh := &fakeGH{}
	rev := &fakeReviewer{results: tc.results()}
	var l *reviewLoop
	switch mode {
	case "plain":
		l = newTestLoop(t, tc.maxRounds, rev, successCoder(), gh)
	case "records":
		l = newRecordedLoop(t, tc.maxRounds, rev, successCoder(), gh).reviewLoop
	case "marked":
		rl, _ := newMarkedLoopOn(t, tc.maxRounds, rev, successCoder(), gh)
		l = rl.reviewLoop
	default:
		t.Fatalf("unknown mode %q", mode)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if tc.setup != nil {
		ctx, cancel = tc.setup(t, gh, l)
	}
	defer cancel()
	got := l.run(ctx)
	if got != tc.want {
		t.Fatalf("%s: outcome = %v, want %v", mode, got, tc.want)
	}
	return tracePromotion(got, gh, l.writeFailed)
}

// TestReviewPromotionWritesAndReadsAreTheSameWithAndWithoutRecords
// characterizes the ordinary review around Ready and the handoff label: the
// outcome, the failure flag and the exact order of every host and GitHub
// action (reads of the checkout and the PR included) are identical with and
// without a checkpoint, so recording adds no read, write or retry.
func TestReviewPromotionWritesAndReadsAreTheSameWithAndWithoutRecords(t *testing.T) {
	for _, tc := range promotionCases() {
		t.Run(tc.name, func(t *testing.T) {
			plain := runPromotion(t, tc, "plain")
			for _, mode := range []string{"records", "marked"} {
				got := runPromotion(t, tc, mode)
				if !reflect.DeepEqual(got, plain) {
					t.Errorf("%s differs from the plain review:\n got  %+v\n want %+v", mode, got, plain)
				}
			}
			if plain.readies != tc.readies || len(plain.labels) != tc.labels {
				t.Errorf("plain review attempted %d Ready and %d label writes, want %d and %d", plain.readies, len(plain.labels), tc.readies, tc.labels)
			}
		})
	}
}
