package delivery

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// readyRace scripts GitHub around the Ready write of the review loop. The PR is
// a Draft until the write is applied. A write can be applied on the server
// while the caller still sees an error (a lost response), or be rejected.
type readyRace struct {
	gh *fakeGH
	mu sync.Mutex
	// applied is set by the Ready write when applyWrite is true.
	applied    bool
	applyWrite bool
	writeErr   error
	// afterWrite adjusts every snapshot read after the Ready write was
	// attempted, whether or not the server applied it.
	afterWrite func(read int, s *github.PRSnapshot)
	// readErr, when set, fails the read with that index counted from the Ready
	// write (1 is the first read after it).
	readErr map[int]error
	// onWrite runs inside the Ready write before it returns.
	onWrite func()
	// onRead runs inside every read after the write (1-based).
	onRead func(read int)

	attempted bool
	// readsAfter counts snapshot reads after the Ready write was attempted.
	readsAfter int
}

func newReadyRace(gh *fakeGH, applyWrite bool, writeErr error) *readyRace {
	return &readyRace{gh: gh, applyWrite: applyWrite, writeErr: writeErr}
}

func (r *readyRace) ready(ctx context.Context, repo, prURL string) error {
	_ = r.gh.ready(ctx, repo, prURL)
	r.mu.Lock()
	r.attempted = true
	r.applied = r.applyWrite
	hook := r.onWrite
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return r.writeErr
}

func (r *readyRace) snapshot(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
	r.mu.Lock()
	if !r.attempted {
		r.mu.Unlock()
		return r.gh.snapshot(ctx, repo, prURL)
	}
	r.readsAfter++
	read := r.readsAfter
	applied := r.applied
	err := r.readErr[read]
	hook := r.onRead
	adjust := r.afterWrite
	r.mu.Unlock()
	if hook != nil {
		hook(read)
	}
	if err != nil {
		return github.PRSnapshot{}, err
	}
	s, _ := r.gh.snapshot(ctx, repo, prURL)
	s.IsDraft = !applied
	if adjust != nil {
		adjust(read, &s)
	}
	return s, nil
}

func (r *readyRace) reads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.readsAfter
}

func readyRaceLoop(t *testing.T, race *readyRace, rev *fakeReviewer) *reviewLoop {
	t.Helper()
	l := newTestLoop(t, 3, rev, successCoder(), race.gh)
	l.ready = race.ready
	l.snapshot = race.snapshot
	return l
}

// assertReadyUntouched checks that exactly one Ready write was attempted and
// that no comment other than the round review was posted and no label added.
func assertReadyUntouched(t *testing.T, gh *fakeGH, wantComments int) {
	t.Helper()
	if gh.readies != 1 {
		t.Errorf("Ready writes = %d, want exactly 1 (never retried)", gh.readies)
	}
	if len(gh.comments) != wantComments {
		t.Errorf("comments = %d, want %d: %q", len(gh.comments), wantComments, gh.comments)
	}
	if wantComments == 1 && strings.Contains(gh.comments[0], "automation stopped") {
		t.Errorf("unexpected escalation note: %q", gh.comments[0])
	}
}

// TestReviewLoopReadyAppliedThenErrorIsAccepted covers a Ready write that
// GitHub applied while the response was lost: a fresh read confirms the
// reviewed head is a non-Draft PR, so the approval stands exactly once.
func TestReviewLoopReadyAppliedThenErrorIsAccepted(t *testing.T) {
	for _, withConflicts := range []bool{false, true} {
		name := "without conflict monitor"
		if withConflicts {
			name = "with conflict monitor"
		}
		t.Run(name, func(t *testing.T) {
			gh := &fakeGH{}
			race := newReadyRace(gh, true, errors.New("private-marker: connection reset"))
			rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			l := readyRaceLoop(t, race, rev)
			var r *conflictRepairer
			if withConflicts {
				e := newRepairEnv(publishedSHA(0))
				e.draft = true
				r = e.repairer(l.prURL)
				l.conflicts = r
			}

			if got := l.run(context.Background()); got != reviewApproved {
				t.Fatalf("outcome = %v, want approved", got)
			}
			if gh.readies != 1 {
				t.Fatalf("Ready writes = %d, want 1: a lost response must not be retried", gh.readies)
			}
			if len(gh.comments) != 1 || strings.Contains(gh.comments[0], "automation stopped") {
				t.Fatalf("comments = %q, want only the round review", gh.comments)
			}
			if len(gh.labels) != 0 || len(gh.pushes) != 0 || l.escalation != "" || l.writeFailed {
				t.Fatalf("labels=%v pushes=%v escalation=%q writeFailed=%t", gh.labels, gh.pushes, l.escalation, l.writeFailed)
			}
			if got := race.reads(); got != 1 {
				t.Fatalf("reads after the write = %d, want exactly one reconciliation read", got)
			}
			if withConflicts && r.draft {
				t.Fatal("conflict monitor still expects a Draft after the confirmed Ready")
			}
			if rev.calls != 1 {
				t.Fatalf("reviewer calls = %d, want 1", rev.calls)
			}
		})
	}
}

// TestReviewLoopReadyRejectedStillEscalates keeps the characterized behavior
// for a write GitHub did not apply: the PR is still the reviewed Draft, so the
// loop hands it to a human once, with the note and label, and never retries.
func TestReviewLoopReadyRejectedStillEscalates(t *testing.T) {
	gh := &fakeGH{}
	race := newReadyRace(gh, false, errors.New("private-marker"))
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	l := readyRaceLoop(t, race, rev)
	r := newRepairEnv(publishedSHA(0))
	r.draft = true
	l.conflicts = r.repairer(l.prURL)
	var local strings.Builder
	l.logger = slog.New(slog.NewTextHandler(&local, nil))

	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	assertPrivateDiagnostic(t, gh.comments[1:], local.String(), "private-marker")
	if gh.readies != 1 || len(gh.comments) != 2 {
		t.Fatalf("readies=%d comments=%d, want one write and round plus escalation notes", gh.readies, len(gh.comments))
	}
	if len(gh.labels) != 1 || gh.labels[0] != automationStoppedLabel || l.escalation != readyFailed {
		t.Fatalf("labels=%v escalation=%q", gh.labels, l.escalation)
	}
	if !l.conflicts.draft {
		t.Fatal("rejected Ready must leave the Draft stage in the conflict monitor")
	}
	// One read to reconcile, then the unchanged escalation guards: one before
	// the note and one right before the label.
	if got := race.reads(); got != 3 {
		t.Fatalf("reads after the write = %d, want reconcile + 2 escalation guards", got)
	}
}

// TestReviewLoopReadyUncertainOutcomeFailsClosed covers states where the
// reconciliation read cannot prove the reviewed head is Ready. The loop never
// accepts them, never retries Ready and never weakens the escalation guard: a
// PR that is no longer a Draft receives no note and no label.
func TestReviewLoopReadyUncertainOutcomeFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		adjust func(s *github.PRSnapshot)
	}{
		{"head changed", func(s *github.PRSnapshot) { s.HeadSHA = publishedSHA(3) }},
		{"identity unverified", func(s *github.PRSnapshot) { s.URLVerified = false }},
		{"other pull request", func(s *github.PRSnapshot) { s.Number = 10; s.URL = "https://github.com/o/r/pull/10" }},
		{"other repository", func(s *github.PRSnapshot) { s.URL = "https://github.com/x/r/pull/9" }},
		{"cross repository head", func(s *github.PRSnapshot) { s.SameRepo = false }},
		{"other base", func(s *github.PRSnapshot) { s.BaseRefName = "release" }},
		{"other branch", func(s *github.PRSnapshot) { s.HeadRefName = "feat/other" }},
		{"human hold", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }},
		{"automation stopped", func(s *github.PRSnapshot) { s.Labels = []string{automationStoppedLabel} }},
		{"labels incomplete", func(s *github.PRSnapshot) { s.LabelsComplete = false }},
		{"unnamed label", func(s *github.PRSnapshot) { s.Labels = []string{" "} }},
		{"draft unknown", func(s *github.PRSnapshot) { s.DraftKnown = false }},
		{"incomplete head", func(s *github.PRSnapshot) { s.HeadSHA = "abc" }},
		{"archive milestone mismatch", func(s *github.PRSnapshot) {
			s.HeadRefName = github.ArchiveBranchName(4)
			s.MilestoneNumber = 5
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{}
			race := newReadyRace(gh, true, errors.New("private-marker"))
			race.afterWrite = func(_ int, s *github.PRSnapshot) { tc.adjust(s) }
			rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
			l := readyRaceLoop(t, race, rev)
			e := newRepairEnv(publishedSHA(0))
			e.draft = true
			l.conflicts = e.repairer(l.prURL)

			if got := l.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated (not approved)", got)
			}
			assertReadyUntouched(t, gh, 1)
			if len(gh.labels) != 0 {
				t.Fatalf("labels = %v: a PR that is not the reviewed Draft must not be written", gh.labels)
			}
			if !l.conflicts.draft {
				t.Fatal("unconfirmed Ready must not change the Draft stage in the conflict monitor")
			}
		})
	}
}

// TestReviewLoopReadyRecoveredLabelsChangedFailsClosed pins the labels that
// proved attribution of a recovered PR: if they changed, a Ready PR is not
// accepted as ours.
func TestReviewLoopReadyRecoveredLabelsChangedFailsClosed(t *testing.T) {
	gh := &fakeGH{}
	race := newReadyRace(gh, true, errors.New("lost"))
	race.afterWrite = func(_ int, s *github.PRSnapshot) { s.Labels = []string{"agent:codex", "extra"} }
	l := readyRaceLoop(t, race, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
	e := newRepairEnv(publishedSHA(0))
	e.draft = true
	l.conflicts = e.repairer(l.prURL)
	l.conflicts.recoveredLabels = map[string]struct{}{"agent:codex": {}}
	race.gh.remoteHead = publishedSHA(0)
	// Before the write the labels match, so the review itself is admitted.
	base := l.snapshot
	l.snapshot = func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
		s, err := base(ctx, repo, prURL)
		if !race.attempted {
			s.Labels = []string{"agent:codex"}
		}
		return s, err
	}

	if got := l.run(context.Background()); got != reviewEscalated {
		t.Fatalf("outcome = %v, want escalated", got)
	}
	assertReadyUntouched(t, gh, 1)
	if len(gh.labels) != 0 {
		t.Fatalf("labels = %v", gh.labels)
	}
}

// TestReviewLoopReadyUnreadableReconciliation covers a failed reconciliation
// read. It is never treated as proof of success, even if later reads show a
// Ready PR; a PR confirmed to be the reviewed Draft is still handed to a human.
func TestReviewLoopReadyUnreadableReconciliation(t *testing.T) {
	readErr := errors.New("gh pr view: timeout")
	for _, tc := range []struct {
		name       string
		applied    bool
		readErr    map[int]error
		wantNotes  int
		wantLabels int
	}{
		{"unreadable then Ready", true, map[int]error{1: readErr}, 1, 0},
		{"unreadable then Draft", false, map[int]error{1: readErr}, 2, 1},
		{"unreadable always", true, map[int]error{1: readErr, 2: readErr, 3: readErr}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGH{}
			race := newReadyRace(gh, tc.applied, errors.New("lost"))
			race.readErr = tc.readErr
			l := readyRaceLoop(t, race, &fakeReviewer{results: []*runner.ReviewResult{approve()}})

			if got := l.run(context.Background()); got != reviewEscalated {
				t.Fatalf("outcome = %v, want escalated", got)
			}
			assertReadyUntouched(t, gh, tc.wantNotes)
			if len(gh.labels) != tc.wantLabels {
				t.Fatalf("labels = %v, want %d", gh.labels, tc.wantLabels)
			}
		})
	}
}

// TestReviewLoopReadyEndedPRStopsWithoutWrites keeps merged and closed
// handling: the loop reports the terminal state and writes nothing more.
func TestReviewLoopReadyEndedPRStopsWithoutWrites(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  reviewOutcome
	}{
		{"MERGED", reviewMerged},
		{"CLOSED", reviewClosed},
	} {
		t.Run(tc.state, func(t *testing.T) {
			gh := &fakeGH{}
			race := newReadyRace(gh, true, errors.New("lost"))
			race.afterWrite = func(_ int, s *github.PRSnapshot) { s.State = tc.state }
			l := readyRaceLoop(t, race, &fakeReviewer{results: []*runner.ReviewResult{approve()}})

			if got := l.run(context.Background()); got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
			assertReadyUntouched(t, gh, 1)
			if len(gh.labels) != 0 || race.reads() != 1 {
				t.Fatalf("labels=%v reads=%d, want no writes and one read", gh.labels, race.reads())
			}
		})
	}
}

// TestReviewLoopReadyCancellation checks that shutdown during or after the
// Ready write reports cancellation: no reconciliation read after cancel, no
// escalation and no acceptance.
func TestReviewLoopReadyCancellation(t *testing.T) {
	t.Run("during the write", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gh := &fakeGH{}
		race := newReadyRace(gh, true, context.Canceled)
		race.onWrite = cancel
		l := readyRaceLoop(t, race, &fakeReviewer{results: []*runner.ReviewResult{approve()}})

		if got := l.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled", got)
		}
		assertReadyUntouched(t, gh, 1)
		if len(gh.labels) != 0 || race.reads() != 0 {
			t.Fatalf("labels=%v reads=%d, want no writes and no read after cancellation", gh.labels, race.reads())
		}
	})
	t.Run("during the reconciliation read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gh := &fakeGH{}
		race := newReadyRace(gh, true, errors.New("lost"))
		race.onRead = func(int) { cancel() }
		l := readyRaceLoop(t, race, &fakeReviewer{results: []*runner.ReviewResult{approve()}})
		e := newRepairEnv(publishedSHA(0))
		e.draft = true
		l.conflicts = e.repairer(l.prURL)

		if got := l.run(ctx); got != reviewCanceled {
			t.Fatalf("outcome = %v, want canceled even though the read succeeded", got)
		}
		assertReadyUntouched(t, gh, 1)
		if len(gh.labels) != 0 || race.reads() != 1 || !l.conflicts.draft {
			t.Fatalf("labels=%v reads=%d draft=%t", gh.labels, race.reads(), l.conflicts.draft)
		}
	})
}
