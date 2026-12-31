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
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const alwaysStale = 1 << 20

type laggingRepair struct {
	*readyRepairFixture
	request        readypr.Repair
	staleSnapshots int
	staleListings  int
	laterListings  []string
	contended      bool
	foreignListing string
	foreignHead    string
	snapshotErr    error
	afterPush      func(*github.PRSnapshot)
	claimErr       error
	sleeps         []time.Duration
	onSleep        func()
	reviewer       *fakeReviewer
	comments       []string
	writes         string
	readies        int
}

func newLaggingRepair(t *testing.T, conflict bool) *laggingRepair {
	t.Helper()
	l := &laggingRepair{reviewer: &fakeReviewer{results: []*runner.ReviewResult{approve()}}}
	if conflict {
		l.readyRepairFixture = newRepairableReadyConflict(t)
		l.request = readypr.Repair{Head: l.head, Conflict: true}
	} else {
		l.readyRepairFixture = newReadyCIFixture(t)
		l.request = readypr.Repair{Head: l.head, Failed: &github.FailedRunAttempt{RunID: 7, Attempt: 2}}
		l.coderDoes(func(_ int, _, dir string) (*runner.CoderResult, error) {
			commitFix(t, dir, "ci-fix")
			return fixSuccess()
		})
	}
	l.writes = recordReadyReportWrites(t)
	l.worker.reviewEnabled = true
	l.worker.draft = func(context.Context, string, string) error { l.snapshot.IsDraft = true; return nil }
	l.pending.observer.snapshot = l.readSnapshot
	l.worker.claim, l.worker.listedClaim = l.readClaim, l.readListedClaim
	newLoop := l.worker.newReviewLoop
	l.worker.newReviewLoop = func(issue *github.Issue, prompt taskPrompts, dir, branch, url string, logger *slog.Logger) *reviewLoop {
		loop := newLoop(issue, prompt, dir, branch, url, logger)
		loop.sleep = l.sleep
		loop.newReviewer = func(int) runner.Reviewer { return l.reviewer }
		loop.comment = func(_ context.Context, _, _, body string) error {
			l.comments = append(l.comments, body)
			return nil
		}
		loop.ready = func(context.Context, string, string) error {
			l.readies++
			l.snapshot.IsDraft = false
			return nil
		}
		return loop
	}
	build := l.worker.newRepairer
	l.worker.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, logger *slog.Logger) *conflictRepairer {
		r := build(dir, branch, url, subject, prompt, logger)
		r.sleep = l.sleep
		return r
	}
	return l
}

func (l *laggingRepair) sleep(ctx context.Context, d time.Duration) error {
	l.sleeps = append(l.sleeps, d)
	if l.onSleep != nil {
		l.onSleep()
	}
	return ctx.Err()
}

func (l *laggingRepair) pushed() bool { return l.remoteHead() != l.head }

func (l *laggingRepair) readSnapshot(context.Context, string, string) (github.PRSnapshot, error) {
	s := l.snapshot
	s.HeadSHA = l.head
	if !l.pushed() {
		return s, nil
	}
	if l.afterPush != nil {
		l.afterPush(&s)
	}
	switch {
	case l.snapshotErr != nil:
		return github.PRSnapshot{}, l.snapshotErr
	case l.staleSnapshots > 0:
		l.staleSnapshots--
		return s, nil
	case l.foreignHead != "":
		s.HeadSHA = l.foreignHead
	default:
		s.HeadSHA = l.remoteHead()
	}
	s.Mergeable = "MERGEABLE"
	return s, nil
}

func (l *laggingRepair) readClaim(ctx context.Context, repo string, number int, want string) (github.PRIssueClaim, error) {
	claim, err := l.readListedClaim(ctx, repo, number)
	if err == nil && claim.HeadSHA != want {
		return github.PRIssueClaim{}, fmt.Errorf("verify claim: %w", &github.HeadMismatchError{URL: rsPR, Published: claim.HeadSHA, Local: want})
	}
	return claim, err
}

func (l *laggingRepair) readListedClaim(_ context.Context, repo string, number int) (github.PRIssueClaim, error) {
	listed := l.head
	if l.pushed() {
		if l.claimErr != nil {
			return github.PRIssueClaim{}, l.claimErr
		}
		switch {
		case l.staleListings > 0:
			l.staleListings--
		case l.contended:
			return github.PRIssueClaim{}, &github.ClaimContendedError{Issue: 97, Numbers: []int{117}}
		case len(l.laterListings) > 0:
			listed, l.laterListings = l.laterListings[0], l.laterListings[1:]
			if listed == "" {
				listed = l.remoteHead()
			}
		case l.foreignListing != "":
			listed = l.foreignListing
		default:
			listed = l.remoteHead()
		}
	}
	return github.PRIssueClaim{Repo: repo, PRNumber: number, PRURL: rsPR, HeadRef: rsBranch, HeadSHA: listed, IssueNumber: 97}, nil
}

func (l *laggingRepair) reported() string {
	if !testcmd.Exists(l.writes) {
		return ""
	}
	return testcmd.Read(l.writes)
}

func noWait(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func forEachReadyRepair(t *testing.T, run func(t *testing.T, conflict bool)) {
	t.Helper()
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "CI", true: "conflict"}[conflict], func(t *testing.T) { run(t, conflict) })
	}
}

func TestReadyRepairReviewsHeadAfterReadLag(t *testing.T) {
	for _, tc := range []struct {
		name                string
		snapshots, listings int
	}{
		{"stale snapshot and current listing", 1, 0},
		{"current snapshot and stale listing", 0, 1},
		{"both stale", 2, 2},
		{"snapshot stale until the last retry", len(previousHeadRetryDelays), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEachReadyRepair(t, func(t *testing.T, conflict bool) {
				l := newLaggingRepair(t, conflict)
				l.staleSnapshots, l.staleListings = tc.snapshots, tc.listings
				if got := l.repair(l.request); got != "" {
					t.Fatalf("outcome %s, comments %q", got, l.comments)
				}
				state := l.pending.observer.state
				if l.reviewer.calls != 1 || l.readies != 1 || l.snapshot.IsDraft || state.expectedHead != l.remoteHead() || state.previousHead != "" {
					t.Fatalf("reviews %d, readies %d, Draft %v, state %+v", l.reviewer.calls, l.readies, l.snapshot.IsDraft, state)
				}
				if want := max(tc.snapshots, tc.listings); len(l.sleeps) != want || l.reported() != "" {
					t.Fatalf("waits %v, want %d; writes %q", l.sleeps, want, l.reported())
				}
			})
		})
	}
}

func (l *laggingRepair) requireHandoff(t *testing.T, got readypr.Outcome, reason escalationReason, waits int) {
	t.Helper()
	if got != readypr.Escalated || l.reviewer.calls != 0 || l.readies != 0 || !l.snapshot.IsDraft {
		t.Fatalf("outcome %s, reviews %d, readies %d, Draft %v", got, l.reviewer.calls, l.readies, l.snapshot.IsDraft)
	}
	if len(l.comments) != 1 || !strings.Contains(l.comments[0], string(reason)) || l.reported() != "label\n" {
		t.Fatalf("comments %q, writes %q, want one report of %q and the label", l.comments, l.reported(), reason)
	}
	if len(l.sleeps) != waits {
		t.Fatalf("waits %v, want %d", l.sleeps, waits)
	}
}

func TestReadyRepairReportsLastingReadLag(t *testing.T) {
	for _, tc := range []struct {
		name                string
		snapshots, listings int
	}{
		{"snapshot stays stale", alwaysStale, 0},
		{"listing stays stale", 0, alwaysStale},
		{"both stay stale", alwaysStale, alwaysStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEachReadyRepair(t, func(t *testing.T, conflict bool) {
				l := newLaggingRepair(t, conflict)
				l.staleSnapshots, l.staleListings = tc.snapshots, tc.listings
				l.requireHandoff(t, l.repair(l.request), headUnverified, len(previousHeadRetryDelays))
			})
		})
	}
}

func TestReadyRepairStopsAtForeignHeadWithoutRetry(t *testing.T) {
	foreign := publishedSHA(2)
	for _, tc := range []struct {
		name              string
		snapshot, listing string
		snapshots, stale  int
	}{
		{"snapshot and listing", foreign, foreign, 0, 0},
		{"listing only", "", foreign, 0, 0},
		{"snapshot only", foreign, "", 0, 0},
		{"stale snapshot", "", foreign, alwaysStale, 0},
		{"stale listing", foreign, "", 0, alwaysStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLaggingRepair(t, false)
			l.foreignHead, l.foreignListing, l.staleSnapshots, l.staleListings = tc.snapshot, tc.listing, tc.snapshots, tc.stale
			l.requireHandoff(t, l.repair(l.request), headUnverified, 0)
		})
	}
}

func TestReadyRepairReportsAfterFailedReads(t *testing.T) {
	forEachReadyRepair(t, func(t *testing.T, conflict bool) {
		l := newLaggingRepair(t, conflict)
		l.snapshotErr = errors.New("temporary GitHub failure")
		l.onSleep = func() { l.snapshotErr = nil }
		l.requireHandoff(t, l.repair(l.request), headUnverified, 1)
	})
}

func TestReadyRepairLeavesIneligiblePRUnwritten(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*github.PRSnapshot)
		claimErr error
		want     readypr.Outcome
	}{
		{"human hold", func(s *github.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }, nil, readypr.Escalated},
		{"stopped", func(s *github.PRSnapshot) { s.Labels = []string{automationStoppedLabel} }, nil, readypr.Escalated},
		{"marked Ready by a person", func(s *github.PRSnapshot) { s.IsDraft = false }, nil, readypr.Escalated},
		{"closed", func(s *github.PRSnapshot) { s.State = "CLOSED" }, nil, readypr.Closed},
		{"merged", func(s *github.PRSnapshot) { s.State = "MERGED" }, nil, readypr.Merged},
		{"claimed by another PR", nil, &github.ClaimContendedError{Issue: 97, Numbers: []int{117}}, readypr.Escalated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLaggingRepair(t, false)
			l.afterPush, l.claimErr = tc.change, tc.claimErr
			if got := l.repair(l.request); got != tc.want || len(l.comments) != 0 || l.reported() != "" || l.reviewer.calls != 0 {
				t.Fatalf("outcome %s, comments %q, writes %q, reviews %d", got, l.comments, l.reported(), l.reviewer.calls)
			}
		})
	}
}

func TestReadyRepairReadRetryStopsOnSignal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal func(*shutdown.Controller)
		saved  bool
	}{
		{"first signal", func(c *shutdown.Controller) { c.Stop() }, true},
		{"second signal", func(c *shutdown.Controller) { c.Force() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEachReadyRepair(t, func(t *testing.T, conflict bool) {
				l := newLaggingRepair(t, conflict)
				d := newDrainReady(t, l.readyRepairFixture)
				l.staleSnapshots = alwaysStale
				l.onSleep = func() { tc.signal(d.c) }
				l.pending.repair = l.worker.run
				got := l.pending.Repair(d.c.Execution(), 2, l.request)
				if got != readypr.Canceled || len(l.sleeps) != 1 || len(l.comments) != 0 || l.reported() != "" {
					t.Fatalf("outcome %s, waits %v, comments %q, writes %q", got, l.sleeps, l.comments, l.reported())
				}
				if tc.saved {
					d.requirePendingReview(t, l.remoteHead())
					return
				}
				if _, err := d.recs.Load(116); !errors.Is(err, store.ErrReviewRecordMissing) {
					t.Fatalf("review record = %v, want none", err)
				}
			})
		})
	}
}

func TestReadyRepairReportsRejectedReviewFixPush(t *testing.T) {
	forEachReadyRepair(t, func(t *testing.T, conflict bool) {
		l := newLaggingRepair(t, conflict)
		l.reviewer.results = []*runner.ReviewResult{requestChanges()}
		newLoop := l.worker.newReviewLoop
		l.worker.newReviewLoop = func(issue *github.Issue, prompt taskPrompts, dir, branch, url string, logger *slog.Logger) *reviewLoop {
			loop := newLoop(issue, prompt, dir, branch, url, logger)
			loop.newCoder = func(int) runner.Coder { return &fakeCoder{result: &runner.CoderResult{Status: "success"}} }
			loop.push = func(context.Context, string, string, string, string, *slog.Logger) (string, error) {
				l.foreignHead, l.foreignListing = publishedSHA(2), publishedSHA(2)
				return "", errors.New("rejected: non-fast-forward")
			}
			return loop
		}
		got := l.repair(l.request)
		if got != readypr.Escalated || len(l.comments) != 2 || !strings.Contains(l.comments[1], string(headChanged)) || l.reported() != "label\n" {
			t.Fatalf("outcome %s, comments %q, writes %q", got, l.comments, l.reported())
		}
	})
}

func TestVerifyHeadRetriesBothDirectionsOfReadLag(t *testing.T) {
	previous, pushed, foreign := publishedSHA(0), publishedSHA(1), publishedSHA(2)
	for _, tc := range []struct {
		name             string
		published, local string
		calls            int
		lag              bool
	}{
		{"stale listing", previous, pushed, 4, true},
		{"stale snapshot", pushed, previous, 4, true},
		{"foreign listing", foreign, pushed, 1, false},
		{"foreign listing and stale snapshot", foreign, previous, 1, false},
		{"stale listing and foreign snapshot", previous, foreign, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			_, err := verifyHeadWithRetry(context.Background(), discardLogger(), previous, pushed, &readRetries{}, noWait, func(context.Context) (string, error) {
				calls++
				return "", &github.HeadMismatchError{Published: tc.published, Local: tc.local}
			})
			if calls != tc.calls || err == nil || errors.Is(err, errPreviousPRHead) != tc.lag {
				t.Fatalf("calls %d, err %v; want %d calls, lag %v", calls, err, tc.calls, tc.lag)
			}
		})
	}
}

func TestIdleRepairReportsStopAfterDraft(t *testing.T) {
	head := publishedSHA(0)
	for _, tc := range []struct {
		name  string
		stale bool
		waits int
	}{
		{"pushed head stays unconfirmed", true, len(previousHeadRetryDelays)},
		{"reads fail before the push", false, len(previousHeadRetryDelays)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRepairEnv(head, head)
			if tc.stale {
				e.conflicts[publishedSHA(1)] = true
			}
			p, _ := fakePublished(e, true, nil, head)
			p.attributed = true
			var reported []escalationReason
			var reportedPR publishedPR
			p.report = func(_ context.Context, pr publishedPR, _ string, reason escalationReason) bool {
				reported, reportedPR = append(reported, reason), pr
				return true
			}
			build := p.newRepairer
			p.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, logger *slog.Logger) *conflictRepairer {
				r := build(dir, branch, url, subject, prompt, logger)
				r.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
					s, err := e.snapshot(ctx, repo, url)
					s.Labels = []string{"agent:codex"}
					if !tc.stale && e.head != head {
						return s, errors.New("temporary GitHub failure")
					}
					s.HeadSHA = head
					return s, err
				}
				return r
			}
			s := snap("CONFLICTING", "OPEN", head)
			s.Labels = []string{"agent:codex"}
			action, err := p.repair(context.Background(), s, &prRepairState{})
			if err != nil || action != (conflictAction{stop: true, outcome: monitorEscalated}) {
				t.Fatalf("action %+v, error %v", action, err)
			}
			if len(reported) != 1 || reported[0] != repairUnconfirmed || !reportedPR.draft || (reportedPR.previousHead == head) != tc.stale {
				t.Fatalf("reported %v on %+v", reported, reportedPR)
			}
			if len(e.sleeps) != tc.waits {
				t.Fatalf("waits %v, want %d", e.sleeps, tc.waits)
			}
		})
	}
}

func TestHandoffCheckAcceptsPreviousHeadOfOwnPush(t *testing.T) {
	previous, pushed := publishedSHA(0), publishedSHA(1)
	pr := publishedPR{repo: "o/r", url: testPRURL, branch: "feat/issue-7-x", draft: true, previousHead: previous}
	heads := []string{previous, pushed, publishedSHA(2)}
	check := pr.escalationCheck(func(context.Context, string, string) (github.PRSnapshot, error) {
		s := draftSnapshot(heads[0])
		heads = heads[1:]
		return s, nil
	}, pushed, false)
	for i, want := range []bool{true, true, false} {
		if err := check(context.Background()); (err == nil) != want {
			t.Fatalf("check %d: %v, want admitted %v", i, err, want)
		}
	}
	stale := draftSnapshot(previous)
	stale.IsDraft = false
	var mismatch *github.HeadMismatchError
	if err := pr.admit(stale, pushed); !errors.As(err, &mismatch) {
		t.Fatalf("a Ready snapshot of the previous head = %v, want a head mismatch", err)
	}
}

func TestReportSnapshotComparesSnapshotAndListing(t *testing.T) {
	previous, pushed, foreign, other := publishedSHA(0), publishedSHA(1), publishedSHA(2), publishedSHA(3)
	for _, tc := range []struct {
		name, snapshot, listing, want string
	}{
		{"both current", pushed, pushed, pushed},
		{"stale snapshot", previous, pushed, previous},
		{"stale listing", pushed, previous, pushed},
		{"foreign listing", pushed, foreign, foreign},
		{"foreign snapshot", foreign, previous, foreign},
		{"one foreign head", foreign, foreign, foreign},
		{"two foreign heads", foreign, other, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := reportSnapshot(func(context.Context, string, string) (github.PRSnapshot, error) {
				return draftSnapshot(tc.snapshot), nil
			}, &prRepairState{previousHead: previous, expectedHead: pushed}, func(context.Context, github.PRSnapshot) (string, error) {
				return tc.listing, nil
			})
			got, err := read(context.Background(), "o/r", testPRURL)
			if (err == nil) != (tc.want != "") || err == nil && got.HeadSHA != tc.want {
				t.Fatalf("head %s, error %v, want %s", got.HeadSHA, err, tc.want)
			}
		})
	}
}

func TestReadyRepairReportsThroughAlternatingListings(t *testing.T) {
	forEachReadyRepair(t, func(t *testing.T, conflict bool) {
		l := newLaggingRepair(t, conflict)
		l.staleListings = len(previousHeadRetryDelays) + 1
		l.laterListings = []string{l.head, "", l.head, "", l.head, "", l.head, ""}
		l.requireHandoff(t, l.repair(l.request), headUnverified, len(previousHeadRetryDelays))
	})
	t.Run("another PR claims the issue before the report", func(t *testing.T) {
		l := newLaggingRepair(t, false)
		l.staleListings = alwaysStale
		l.onSleep = func() {
			if len(l.sleeps) == len(previousHeadRetryDelays) {
				l.staleListings = 1
				l.contended = true
			}
		}
		if got := l.repair(l.request); got != readypr.Escalated || len(l.comments) != 0 || l.reported() != "" {
			t.Fatalf("outcome %s, comments %q, writes %q", got, l.comments, l.reported())
		}
	})
}

func laggingReadback(reads ...string) (*conflictRepairer, *[]time.Duration, *int) {
	previous, pushed := publishedSHA(0), publishedSHA(1)
	r := newRepairEnv(pushed).repairer(testPRURL)
	r.expectedHead = previous
	r.recordPush(previous, pushed)
	count, waits := 0, []time.Duration{}
	r.sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	r.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		read := reads[count%len(reads)]
		count++
		s := snap("CONFLICTING", "OPEN", previous)
		switch read {
		case "error":
			return s, errors.New("temporary GitHub failure")
		case "pushed":
			s.HeadSHA = pushed
		}
		return s, nil
	}
	return r, &waits, &count
}

func TestReadbackAfterPushSharesOneBudget(t *testing.T) {
	pushed := publishedSHA(1)
	for _, tc := range []struct {
		name  string
		reads []string
		want  gateResult
	}{
		{"errors before each stale head", []string{"error", "error", "error", "previous"}, gateHeadUnconfirmed},
		{"alternating failures", []string{"previous", "error"}, gateBlocked},
		{"only errors", []string{"error"}, gateBlocked},
		{"only stale heads", []string{"previous"}, gateHeadUnconfirmed},
		{"confirmed on the last read", []string{"error", "previous", "error", "pushed"}, gateClean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, waits, reads := laggingReadback(tc.reads...)
			if got := r.verifyPublishedHead(context.Background(), pushed); got != tc.want {
				t.Fatalf("gate %s, want %s", got, tc.want)
			}
			var total time.Duration
			for _, d := range *waits {
				total += d
			}
			if *reads != len(previousHeadRetryDelays)+1 || len(*waits) != len(previousHeadRetryDelays) || total > previousHeadRetryLimit {
				t.Fatalf("reads %d, waits %v", *reads, *waits)
			}
			if tc.want == gateClean {
				return
			}
			r.verifyPublishedHead(context.Background(), pushed)
			if *reads != len(previousHeadRetryDelays)+2 || len(*waits) != len(previousHeadRetryDelays) {
				t.Fatalf("a second check renewed the budget: reads %d, waits %v", *reads, *waits)
			}
			r.recordPush(pushed, publishedSHA(2))
			if *r.readbackRetries() != (readRetries{}) {
				t.Fatal("the next push did not start a new budget")
			}
		})
	}
}

func TestReadbackAfterPushStopsAtDeadline(t *testing.T) {
	r, waits, reads := laggingReadback("error", "previous")
	retries := r.readbackRetries()
	*retries = readRetries{used: 1, deadline: time.Now()}
	if got := r.verifyPublishedHead(context.Background(), publishedSHA(1)); got != gateBlocked || *reads != 1 || len(*waits) != 0 {
		t.Fatalf("gate %s, reads %d, waits %v", got, *reads, *waits)
	}
	*retries = readRetries{used: 2, deadline: time.Now().Add(time.Second)}
	if delay, ok := retries.next(); !ok || delay > time.Second {
		t.Fatalf("delay %s, allowed %v; want at most the time left", delay, ok)
	}
}

func TestReadbackAfterPushStopsOnSignalDuringFailedReads(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal func(*shutdown.Controller)
	}{
		{"first signal", func(c *shutdown.Controller) { c.Stop() }},
		{"second signal", func(c *shutdown.Controller) { c.Force() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, waits, reads := laggingReadback("error")
			c := shutdown.New(context.Background())
			r.sleep = func(ctx context.Context, d time.Duration) error {
				*waits = append(*waits, d)
				tc.signal(c)
				return ctx.Err()
			}
			if got := r.verifyPublishedHead(c.Execution(), publishedSHA(1)); got != gateCanceled || *reads != 1 || len(*waits) != 1 {
				t.Fatalf("gate %s, reads %d, waits %v", got, *reads, *waits)
			}
		})
	}
}

func (l *laggingRepair) adjustLoop(adjust func(*reviewLoop)) {
	newLoop := l.worker.newReviewLoop
	l.worker.newReviewLoop = func(issue *github.Issue, prompt taskPrompts, dir, branch, url string, logger *slog.Logger) *reviewLoop {
		loop := newLoop(issue, prompt, dir, branch, url, logger)
		adjust(loop)
		return loop
	}
}

func TestReadyRepairReportsReviewerQuota(t *testing.T) {
	forEachReadyRepair(t, func(t *testing.T, conflict bool) {
		t.Run("--once", func(t *testing.T) {
			l := newLaggingRepair(t, conflict)
			l.reviewer.errs = []error{reviewQuota()}
			got := l.repair(l.request)
			if got != readypr.Escalated || l.reviewer.calls != 1 || !l.snapshot.IsDraft || l.reported() != "comment\nlabel\n" {
				t.Fatalf("outcome %s, reviews %d, writes %q", got, l.reviewer.calls, l.reported())
			}
		})
		t.Run("--once with a human hold", func(t *testing.T) {
			l := newLaggingRepair(t, conflict)
			l.reviewer.errs = []error{reviewQuota()}
			l.reviewer.onCall = func() { l.snapshot.Labels = []string{needsHumanReviewLabel} }
			if got := l.repair(l.request); got != readypr.Escalated || l.reported() != "" {
				t.Fatalf("outcome %s, writes %q", got, l.reported())
			}
		})
		t.Run("continuous", func(t *testing.T) {
			l := newLaggingRepair(t, conflict)
			l.reviewer = &fakeReviewer{results: []*runner.ReviewResult{nil, approve()}, errs: []error{reviewQuota()}}
			waits := 0
			l.adjustLoop(func(loop *reviewLoop) {
				loop.waitProvider = func(context.Context, string) error { waits++; return nil }
			})
			if got := l.repair(l.request); got != "" || waits != 1 || l.readies != 1 || l.reported() != "" {
				t.Fatalf("outcome %s, waits %d, readies %d, writes %q", got, waits, l.readies, l.reported())
			}
		})
	})
}

func TestReadyRepairReportsUnsavedReviewOnFirstSignal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(l *laggingRepair, d *drainReady)
		want    readypr.Outcome
		writes  string
	}{
		{"during the push", func(l *laggingRepair, d *drainReady) {
			draft := l.worker.draft
			l.worker.draft = func(ctx context.Context, repo, url string) error { d.c.Stop(); return draft(ctx, repo, url) }
		}, readypr.Escalated, "comment\nlabel\n"},
		{"during the readback", func(l *laggingRepair, d *drainReady) {
			l.staleSnapshots = 1
			l.onSleep = func() { d.c.Stop() }
		}, readypr.Escalated, "comment\nlabel\n"},
		{"second signal during the readback", func(l *laggingRepair, d *drainReady) {
			l.staleSnapshots = 1
			l.onSleep = func() { d.c.Force() }
		}, readypr.Canceled, ""},
		{"human hold", func(l *laggingRepair, d *drainReady) {
			l.staleSnapshots = 1
			l.onSleep = func() { d.c.Stop(); l.snapshot.Labels = []string{needsHumanReviewLabel} }
		}, readypr.Escalated, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLaggingRepair(t, false)
			d := newDrainReady(t, l.readyRepairFixture)
			l.adjustLoop(func(loop *reviewLoop) { loop.records = nil })
			tc.arrange(l, d)
			l.pending.repair = l.worker.run
			got := l.pending.Repair(d.c.Execution(), 2, l.request)
			if got != tc.want || l.reported() != tc.writes || !l.pushed() || l.reviewer.calls != 0 {
				t.Fatalf("outcome %s, writes %q, pushed %v, reviews %d\n%s", got, l.reported(), l.pushed(), l.reviewer.calls, logText(d.logs))
			}
		})
	}
}

func TestReadyRepairStoppedDuringReviewOnFirstSignal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		results []*runner.ReviewResult
		errs    []error
		want    readypr.Outcome
		writes  string
		readies int
		saved   bool
	}{
		{"approval is delivered", []*runner.ReviewResult{approve()}, nil, "", "", 1, false},
		{"requested changes get no fix", []*runner.ReviewResult{requestChanges()}, nil, readypr.Escalated, "comment\nlabel\n", 0, false},
		{"review is refused", nil, []error{shutdown.ErrStopped}, readypr.Canceled, "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLaggingRepair(t, false)
			d := newDrainReady(t, l.readyRepairFixture)
			l.reviewer = &fakeReviewer{results: tc.results, errs: tc.errs, onCall: func() { d.c.Stop() }}
			l.adjustLoop(func(loop *reviewLoop) { loop.newReviewer = func(int) runner.Reviewer { return l.reviewer } })
			l.pending.repair = l.worker.run
			got := l.pending.Repair(d.c.Execution(), 2, l.request)
			if got != tc.want || l.reported() != tc.writes || l.readies != tc.readies || l.reviewer.calls != 1 {
				t.Fatalf("outcome %s, writes %q, readies %d\n%s", got, l.reported(), l.readies, logText(d.logs))
			}
			if tc.saved {
				d.requirePendingReview(t, l.remoteHead())
			}
		})
	}
}
