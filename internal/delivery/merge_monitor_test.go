package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const testPRURL = "https://github.com/o/r/pull/9"

func snap(mergeable, state, head string) github.PRSnapshot {
	return github.PRSnapshot{
		URL: testPRURL, URLVerified: true, Number: 9, State: state, SameRepo: true, BaseRefName: "main",
		HeadRefName: "feat/issue-7-x", HeadSHA: head, Mergeable: mergeable,
		DraftKnown: true, LabelsComplete: true,
	}
}

type scriptedMonitor struct {
	snaps     []github.PRSnapshot
	errs      []error
	reads     int
	sleeps    []time.Duration
	reports   []escalationReason
	conflicts int
	action    func(n int, s github.PRSnapshot) conflictAction
}

func (s *scriptedMonitor) monitor(expected string) *mergeMonitor {
	m := &mergeMonitor{
		mergeObserver: mergeObserver{
			repo: "o/r", prURL: testPRURL, branch: "feat/issue-7-x", poll: time.Minute,
			minRetry: time.Second,
			state:    &prRepairState{expectedHead: expected},
			snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
				i := s.reads
				s.reads++
				var err error
				if i < len(s.errs) {
					err = s.errs[i]
				}
				if i >= len(s.snaps) {
					i = len(s.snaps) - 1
				}
				return s.snaps[i], err
			},
		},
		logger: discardLogger(),
		onConflict: func(_ context.Context, sn github.PRSnapshot) conflictAction {
			s.conflicts++
			if s.action == nil {
				return conflictAction{}
			}
			return s.action(s.conflicts, sn)
		},
		report: func(_ context.Context, _ github.PRSnapshot, _ string, r escalationReason) bool {
			s.reports = append(s.reports, r)
			return true
		},
		sleep: func(ctx context.Context, d time.Duration) error {
			s.sleeps = append(s.sleeps, d)
			return ctx.Err()
		},
	}
	return m
}

func TestMonitorRetriesUnknownAndErrorsWithoutRepair(t *testing.T) {
	head := publishedSHA(0)
	s := &scriptedMonitor{
		snaps: []github.PRSnapshot{{}, snap("UNKNOWN", "OPEN", head), snap("UNKNOWN", "OPEN", head),
			snap("MERGEABLE", "OPEN", head), snap("", "MERGED", head)},
		errs: []error{errors.New("gh: 502")},
	}
	if got := s.monitor(head).run(context.Background()); got != monitorMerged {
		t.Fatalf("outcome = %v", got)
	}
	if s.conflicts != 0 || len(s.reports) != 0 {
		t.Fatalf("inconclusive reads started a repair: conflicts=%d reports=%v", s.conflicts, s.reports)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, time.Minute}
	if len(s.sleeps) != len(want) {
		t.Fatalf("sleeps = %v, want %v", s.sleeps, want)
	}
	for i := range want {
		if s.sleeps[i] != want[i] {
			t.Fatalf("sleeps = %v, want %v", s.sleeps, want)
		}
	}
}

func TestMonitorTerminalStatesFirst(t *testing.T) {
	s := &scriptedMonitor{snaps: []github.PRSnapshot{snap("CONFLICTING", "CLOSED", publishedSHA(0))}}
	if got := s.monitor("").run(context.Background()); got != monitorClosed || s.conflicts != 0 {
		t.Fatalf("outcome=%v conflicts=%d", got, s.conflicts)
	}
	merged := snap("CONFLICTING", "OPEN", publishedSHA(0))
	merged.Merged = true
	s = &scriptedMonitor{snaps: []github.PRSnapshot{merged}}
	if got := s.monitor("").run(context.Background()); got != monitorMerged || s.conflicts != 0 {
		t.Fatalf("outcome=%v conflicts=%d", got, s.conflicts)
	}
}

func TestMonitorKeepsTerminalSnapshotOnShutdown(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		err         error
		want        monitorOutcome
	}{
		{"merged", "MERGED", nil, monitorMerged},
		{"closed", "CLOSED", nil, monitorClosed},
		{"failed read", "CLOSED", context.Canceled, monitorCanceled},
		{"open", "OPEN", nil, monitorCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m := &mergeMonitor{
				logger: discardLogger(),
				mergeObserver: mergeObserver{
					snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
						cancel()
						return snap("CONFLICTING", tc.state, publishedSHA(0)), tc.err
					},
				},
				onConflict: func(context.Context, github.PRSnapshot) conflictAction {
					t.Fatal("started conflict repair after shutdown")
					return conflictAction{}
				},
			}
			if got := m.run(ctx); got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMonitorRepairsConflictAtFactoryHead(t *testing.T) {
	s := &scriptedMonitor{
		snaps: []github.PRSnapshot{snap("CONFLICTING", "OPEN", publishedSHA(0)), snap("UNKNOWN", "OPEN", publishedSHA(1)),
			snap("MERGEABLE", "OPEN", publishedSHA(1)), snap("", "MERGED", publishedSHA(1))},
		action: func(int, github.PRSnapshot) conflictAction { return conflictAction{head: publishedSHA(1)} },
	}
	m := s.monitor("")
	if got := m.run(context.Background()); got != monitorMerged {
		t.Fatalf("outcome = %v", got)
	}
	if s.conflicts != 1 || m.state.expectedHead != publishedSHA(1) {
		t.Fatalf("conflicts=%d head=%s", s.conflicts, m.state.expectedHead)
	}
}

func TestMonitorRereadsPreviousHeadAfterPush(t *testing.T) {
	a, b := publishedSHA(0), publishedSHA(1)
	old := snap("CONFLICTING", "OPEN", a)
	for _, tc := range []struct {
		name string
		tail []github.PRSnapshot
		want monitorOutcome
	}{
		{"catch up", []github.PRSnapshot{snap("MERGEABLE", "OPEN", b), snap("", "MERGED", b)}, monitorMerged},
		{"still stale", nil, monitorEscalated},
		{"closed while stale", []github.PRSnapshot{snap("CONFLICTING", "CLOSED", a)}, monitorClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &scriptedMonitor{
				snaps: append([]github.PRSnapshot{old, old}, tc.tail...),
				action: func(int, github.PRSnapshot) conflictAction {
					return conflictAction{head: b}
				},
			}
			m := s.monitor(a)
			if got := m.run(context.Background()); got != tc.want || s.conflicts != 1 || len(s.reports) != 0 {
				t.Fatalf("outcome=%v reads=%d repairs=%d reports=%v", got, s.reads, s.conflicts, s.reports)
			}
			if tc.tail == nil && s.reads != 2+len(previousHeadRetryDelays) {
				t.Fatalf("read count = %d, want the initial read and bounded stale reads", s.reads)
			}
		})
	}
}

func TestMonitorKeepsTerminalConflictActionOnShutdown(t *testing.T) {
	for _, outcome := range []monitorOutcome{monitorEscalated, monitorHandoff, monitorCanceled} {
		t.Run(outcome.String(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &scriptedMonitor{
				snaps: []github.PRSnapshot{snap("CONFLICTING", "OPEN", publishedSHA(0))},
				action: func(int, github.PRSnapshot) conflictAction {
					action := conflictAction{stop: true, outcome: outcome}
					cancel()
					return action
				},
			}
			if got := s.monitor("").run(ctx); got != outcome {
				t.Fatalf("outcome = %v, want %v", got, outcome)
			}
		})
	}
}

func TestMonitorExternalHeadChangeStopsWrites(t *testing.T) {
	s := &scriptedMonitor{snaps: []github.PRSnapshot{snap("CONFLICTING", "OPEN", publishedSHA(5))}}
	if got := s.monitor(publishedSHA(0)).run(context.Background()); got != monitorEscalated {
		t.Fatalf("outcome = %v", got)
	}
	if s.conflicts != 0 || len(s.reports) != 1 || s.reports[0] != conflictUnsafe {
		t.Fatalf("conflicts=%d reports=%v", s.conflicts, s.reports)
	}
}

func TestMonitorForeignBranchIsNotRepaired(t *testing.T) {
	cross := snap("CONFLICTING", "OPEN", publishedSHA(0))
	cross.SameRepo = false
	s := &scriptedMonitor{snaps: []github.PRSnapshot{cross}}
	if got := s.monitor("").run(context.Background()); got != monitorEscalated || s.conflicts != 0 {
		t.Fatalf("outcome=%v conflicts=%d", got, s.conflicts)
	}
}

func TestMonitorHumanHandoffStaysPaused(t *testing.T) {
	paused := snap("CONFLICTING", "OPEN", publishedSHA(0))
	for _, label := range []string{needsHumanReviewLabel, automationStoppedLabel} {
		paused.Labels = []string{label}
		s := &scriptedMonitor{snaps: []github.PRSnapshot{paused, paused, snap("", "MERGED", publishedSHA(3))}}
		if got := s.monitor(publishedSHA(0)).run(context.Background()); got != monitorMerged {
			t.Fatalf("outcome = %v", got)
		}
		if s.conflicts != 0 || len(s.reports) != 0 {
			t.Fatalf("handed-off PR was repaired: conflicts=%d reports=%v", s.conflicts, s.reports)
		}
	}
}

func TestMonitorEscalationAndCancellation(t *testing.T) {
	s := &scriptedMonitor{
		snaps: []github.PRSnapshot{snap("CONFLICTING", "OPEN", publishedSHA(0))},
		action: func(int, github.PRSnapshot) conflictAction {
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictRepairsExhausted}
		},
	}
	if got := s.monitor("").run(context.Background()); got != monitorEscalated ||
		len(s.reports) != 1 || s.reports[0] != conflictRepairsExhausted {
		t.Fatalf("outcome=%v reports=%v", got, s.reports)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s = &scriptedMonitor{snaps: []github.PRSnapshot{snap("MERGEABLE", "OPEN", publishedSHA(0))}}
	m := s.monitor("")
	m.sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	if got := m.run(ctx); got != monitorCanceled {
		t.Fatalf("outcome = %v", got)
	}
}

func TestMonitorOutcomeMapping(t *testing.T) {
	for o, want := range map[monitorOutcome]PROutcome{
		monitorMerged: PRMerged, monitorCanceled: PRCanceled,
		monitorClosed: PRClosed, monitorEscalated: PRClosed, monitorHandoff: PRClosed,
	} {
		if got := o.toPROutcome(); got != want {
			t.Errorf("%v -> %v, want %v", o, got, want)
		}
	}
}

func TestPROutcomeValues(t *testing.T) {
	for got, want := range map[PROutcome]string{PRMerged: "merged", PRClosed: "closed", PRCanceled: "canceled"} {
		if string(got) != want {
			t.Errorf("outcome %q, want %q", got, want)
		}
	}
}

func adapterSnapshotJSON(state, mergedAt, mergeable string) string {
	return renderResponse("merge-snapshot.json", map[string]any{
		"URL":       testPRURL,
		"State":     state,
		"MergedAt":  mergedAt,
		"Head":      publishedSHA(0),
		"Mergeable": mergeable,
	})
}

func TestMonitorWaitsThroughRealSnapshotAdapter(t *testing.T) {
	const mergedAt = "2026-12-16T00:00:00Z"
	for _, tc := range []struct {
		name, final string
		want        monitorOutcome
	}{
		{"merged state", adapterSnapshotJSON("MERGED", mergedAt, "UNKNOWN"), monitorMerged},
		{"mergedAt without merged state", adapterSnapshotJSON("OPEN", mergedAt, "UNKNOWN"), monitorMerged},
		{"closed", adapterSnapshotJSON("CLOSED", "", "UNKNOWN"), monitorClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			responses := []struct {
				out string
				err error
			}{
				{err: errors.New("gh: 502")},
				{out: adapterSnapshotJSON("OPEN", "", "UNKNOWN")},
				{out: adapterSnapshotJSON("OPEN", "", "MERGEABLE")},
				{out: tc.final},
			}
			var calls [][]string
			client := github.NewClient(func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, args)
				r := responses[len(calls)-1]
				return r.out, r.err
			})
			s := &scriptedMonitor{}
			m := s.monitor(publishedSHA(0))
			m.snapshot = client.FetchPRSnapshot
			m.onConflict = func(context.Context, github.PRSnapshot) conflictAction {
				t.Error("started conflict repair")
				return conflictAction{}
			}
			if got := m.run(context.Background()); got != tc.want {
				t.Fatalf("outcome = %v, want %v", got, tc.want)
			}
			if len(calls) != len(responses) {
				t.Fatalf("gh calls = %d, want %d", len(calls), len(responses))
			}
			want := []time.Duration{time.Second, 2 * time.Second, time.Minute}
			if fmt.Sprint(s.sleeps) != fmt.Sprint(want) {
				t.Fatalf("sleeps = %v, want %v", s.sleeps, want)
			}
		})
	}
}

func TestMonitorCancelsStalledSnapshotFetch(t *testing.T) {
	started := make(chan struct{})
	client := github.NewClient(func(ctx context.Context, _ ...string) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	})
	s := &scriptedMonitor{}
	m := s.monitor(publishedSHA(0))
	m.snapshot = client.FetchPRSnapshot
	m.poll = time.Hour

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan monitorOutcome, 1)
	go func() { done <- m.run(ctx) }()
	<-started
	cancel()
	select {
	case got := <-done:
		if got != monitorCanceled || got.toPROutcome() != PRCanceled {
			t.Errorf("outcome = %v (%q), want canceled", got, got.toPROutcome())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("monitor did not return after cancellation")
	}
}

func TestPRRegistryDeduplicates(t *testing.T) {
	r := newPRRegistry()
	if r.acquire(testPRURL) == nil || r.acquire("https://github.com/O/R/pull/9") != nil {
		t.Fatal("same PR acquired twice")
	}
	other := "https://github.com/o/other/pull/9"
	if state := r.acquire(other); state == nil || state.repairs != 0 {
		t.Fatal("the same number in another repository must have its own budget")
	}
	r.release(other)
	if !r.watched(testPRURL) {
		t.Fatal("not watched")
	}
	r.release(testPRURL)
	if r.watched(testPRURL) || r.acquire(testPRURL) == nil {
		t.Fatal("release did not clear")
	}
}

func TestIssueReviewHandsOffRepairBudgetAndHead(t *testing.T) {
	ctx := context.Background()
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer("")
	if got := r.ensureClean(ctx, nil); got != gateRepaired {
		t.Fatalf("publication gate = %v, want repaired", got)
	}
	registry := newPRRegistry()
	if !r.trackPR(registry, testPRURL, r.head) {
		t.Fatal("could not track the published issue PR")
	}
	rev := &fakeReviewer{results: []*runner.ReviewResult{requestChanges(), requestChanges()}}
	gh := &fakeGH{headFn: func(int) (string, error) { return e.head, nil }, pushHead: publishedSHA(2), initialHead: publishedSHA(1)}
	fix := successCoder()
	fix.onCall = func() { e.head = publishedSHA(2) }
	loop := newTestLoop(t, 2, rev, fix, gh)
	loop.conflicts = r
	e.remoteHead = publishedSHA(1)
	if got := loop.run(ctx); got != reviewEscalated || !loop.handedOff() {
		t.Fatalf("review = %v, escalation = %s, want normal handoff", got, loop.escalation)
	}
	registry.release(testPRURL)
	e.remoteHead = publishedSHA(2)
	if len(gh.pushes) != 1 || len(gh.comments) != 3 || !strings.Contains(gh.comments[1], publishedSHA(2)) {
		t.Fatalf("review did not bind the second round to the pushed fix: pushes=%v comments=%q", gh.pushes, gh.comments)
	}

	published, _ := fakePublished(e, false, nil, "")
	published.prepare = func(context.Context, int, string) (string, string, func(), error) {
		return "/repair", e.head, func() {}, nil
	}
	e.nextHead = func(n int) string { return publishedSHA(n + 1) }
	pr := trackedPR(9, e.head)
	pr.URL = "https://github.com/O/R/pull/9/"
	var reports []escalationReason
	var lastHead string
	c := conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: registry,
		listOpen: func(context.Context) ([]github.PullRequest, error) {
			pr.HeadSHA = e.head
			return []github.PullRequest{pr}, nil
		},
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
			s := idleSnapshot(pr, "CONFLICTING")
			s.URL = testPRURL
			if lastHead != "" {
				s.HeadSHA, lastHead = lastHead, ""
			}
			return s, nil
		},
		sleep:  func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		repair: published.repair,
		report: func(_ context.Context, _ github.PRSnapshot, reason escalationReason, _ bool) bool {
			reports = append(reports, reason)
			return true
		},
	}
	for attempt := 2; attempt <= maxConflictRepairs; attempt++ {
		e.conflicts[e.head] = true
		old := e.head
		if got := c.onIdle(ctx); !got.Changed || got.Failed {
			t.Fatalf("attempt %d: result=%+v reports=%v", attempt, got, reports)
		}
		if want := "attempt " + strconv.Itoa(attempt) + "/"; !strings.Contains(e.coderPrompts[attempt-1], want) {
			t.Fatalf("attempt %d prompt lacks %q", attempt, want)
		}
		lastHead = old
	}
	e.conflicts[e.head] = true
	if got := c.onIdle(ctx); got.Changed || !got.Failed || len(reports) != 1 || reports[0] != conflictRepairsExhausted {
		t.Fatalf("exhausted: result=%+v reports=%v", got, reports)
	}

	e.head = publishedSHA(5)
	if got := c.onIdle(ctx); got.Changed || !got.Failed || len(reports) != 2 || reports[1] != conflictUnsafe {
		t.Fatalf("external head: result=%+v reports=%v", got, reports)
	}
	if len(e.coderPrompts) != maxConflictRepairs || len(e.pushes) != maxConflictRepairs-1 {
		t.Fatalf("conflict repairs = %d, published pushes = %v", len(e.coderPrompts), e.pushes)
	}
}

func TestSkippedRepairDoesNotExhaustBudgetAtReconciliation(t *testing.T) {
	ctx := context.Background()
	head := publishedSHA(0)
	s := snap("CONFLICTING", "OPEN", head)
	e := newRepairEnv(head, head)
	registry := newPRRegistry()
	r := e.repairer("")
	r.repairs = maxConflictRepairs - 1
	if !r.trackPR(registry, s.URL, head) {
		t.Fatal("could not track the published issue PR")
	}
	gate := newProviderGate(nil, nil, true, "claude", discardLogger())
	gate.markExhausted("claude", roleImplementation, quotaErr(time.Time{}))
	newCoder := func(int) runner.Coder {
		return gatedCoder{gate: gate, inner: repairCoder{e}, provider: "claude", role: roleConflict}
	}
	r.newCoder = newCoder
	m := (&scriptedMonitor{snaps: []github.PRSnapshot{s}}).monitor(head)
	m.state = r.prRepairState
	m.onConflict = func(ctx context.Context, _ github.PRSnapshot) conflictAction {
		return resolvePublishedConflict(ctx, discardLogger(), r, false, nil, nil)
	}
	if got := m.run(ctx); got != monitorEscalated {
		t.Fatalf("monitor = %v, want the quota stop", got)
	}
	registry.release(s.URL)

	p, _ := fakePublished(e, false, nil, head)
	newRepairer := p.newRepairer
	p.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, logger *slog.Logger) *conflictRepairer {
		r := newRepairer(dir, branch, url, subject, prompt, logger)
		r.newCoder = newCoder
		return r
	}
	pr := trackedPR(s.Number, head)
	pr.HeadRef = s.HeadRefName
	var reports []escalationReason
	c := conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: registry,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return []github.PullRequest{pr}, nil },
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
			return idleSnapshot(pr, "CONFLICTING"), nil
		},
		repair: p.repair,
		report: func(_ context.Context, _ github.PRSnapshot, reason escalationReason, _ bool) bool {
			reports = append(reports, reason)
			return true
		},
	}
	res := c.onIdle(ctx)
	state := registry.acquire(s.URL)
	if !res.Failed || res.Changed || len(reports) != 0 || state == nil || state.repairs != maxConflictRepairs-1 || len(e.coderPrompts) != 0 {
		t.Fatalf("idle result=%+v reports=%v state=%+v coder calls=%d", res, reports, state, len(e.coderPrompts))
	}
	registry.release(s.URL)
}

func TestResolvePublishedConflictAfterApproval(t *testing.T) {
	rev := &fakeReviewer{results: []*runner.ReviewResult{approve()}}
	gh := &fakeGH{}
	l := newTestLoop(t, 3, rev, successCoder(), gh)
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer(testPRURL)
	r.push = gh.push
	var order []string
	draft := func(context.Context, string, string) error {
		order = append(order, "draft")
		e.draft = true
		return nil
	}
	e.onCoder = func(context.Context) { order = append(order, "coder") }

	action := resolvePublishedConflict(context.Background(), discardLogger(), r, true, draft, func() *reviewLoop { return l })
	if action.stop || action.head != publishedSHA(1) {
		t.Fatalf("action = %+v", action)
	}
	if len(order) != 2 || order[0] != "draft" || order[1] != "coder" {
		t.Fatalf("order = %v, want draft before coder", order)
	}
	if rev.calls != 1 || gh.readies != 1 || len(gh.pushes) != 1 {
		t.Fatalf("reviews=%d readies=%d pushes=%v", rev.calls, gh.readies, gh.pushes)
	}
}

func TestResolvePublishedConflictReviewStoppedByPause(t *testing.T) {
	cases := []struct {
		name string
		snap github.PRSnapshot
		wait bool
		want monitorOutcome
		stop escalationReason
	}{
		{"merged", github.PRSnapshot{State: "MERGED", Merged: true, HeadSHA: publishedSHA(1)}, true, monitorMerged, ""},
		{"closed", github.PRSnapshot{State: "CLOSED", HeadSHA: publishedSHA(1)}, true, monitorClosed, ""},
		{"no wait", github.PRSnapshot{}, false, monitorEscalated, repairQuotaExhausted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rev := &fakeReviewer{results: []*runner.ReviewResult{nil}, errs: []error{reviewQuota()}}
			gh := &fakeGH{}
			l := newTestLoop(t, 3, rev, successCoder(), gh)
			if tc.wait {
				snap := tc.snap
				enablePause(l, &pausedPR{snap: func(read int) (github.PRSnapshot, error) {
					if read == 1 {
						return draftSnapshot(publishedSHA(1)), nil
					}
					snapshot := draftSnapshot(publishedSHA(1))
					snapshot.State = snap.State
					return snapshot, nil
				}})
			}
			e := newRepairEnv(publishedSHA(0), publishedSHA(0))
			r := e.repairer(testPRURL)
			r.push = gh.push
			draft := func(context.Context, string, string) error { e.draft = true; return nil }

			action := resolvePublishedConflict(context.Background(), discardLogger(), r, true, draft,
				func() *reviewLoop { return l })
			if !action.stop || action.outcome != tc.want || action.escalate != tc.stop {
				t.Fatalf("action = %+v, want stop with %v and reason %q", action, tc.want, tc.stop)
			}
			if len(gh.comments) != 0 || len(gh.labels) != 0 {
				t.Fatalf("comments=%q labels=%v", gh.comments, gh.labels)
			}
		})
	}
}

func TestResolvePublishedConflictWithoutReview(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer(testPRURL)
	draft := func(context.Context, string, string) error {
		t.Fatal("PR returned to Draft without configured review")
		return nil
	}
	action := resolvePublishedConflict(context.Background(), discardLogger(), r, false, draft,
		func() *reviewLoop { t.Fatal("review loop without review"); return nil })
	if action.stop || action.head != publishedSHA(1) || len(e.pushes) != 1 {
		t.Fatalf("action=%+v pushes=%v", action, e.pushes)
	}
}

func TestResolvePublishedConflictDraftFailure(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer(testPRURL)
	draft := func(context.Context, string, string) error { return errors.New("forbidden") }
	action := resolvePublishedConflict(context.Background(), discardLogger(), r, true, draft, nil)
	if !action.stop || action.escalate != conflictDraftFailed || len(e.coderPrompts) != 0 {
		t.Fatalf("action=%+v coder=%d", action, len(e.coderPrompts))
	}
}

func TestResolvePublishedConflictStaleGitHubConflict(t *testing.T) {
	e := newRepairEnv(publishedSHA(0))
	action := resolvePublishedConflict(context.Background(), discardLogger(), e.repairer(testPRURL), true, nil, nil)
	if action.stop || action.head != "" || len(e.coderPrompts) != 0 {
		t.Fatalf("action=%+v coder=%d", action, len(e.coderPrompts))
	}
}

func TestIssueAndArchiveBranches(t *testing.T) {
	for branch, want := range map[string]int{
		"feat/issue-72-conflicts": 72, "fix/issue-7": 7, "issue-3-x": 3, "feat/tissue-4": 0, "feat/x": 0,
	} {
		if got := issueFromBranch(branch); got != want {
			t.Errorf("issueFromBranch(%q) = %d, want %d", branch, got, want)
		}
	}
	if !isArchiveBranch(github.ArchiveBranchName(5)) || isArchiveBranch("feat/issue-5") {
		t.Fatal("isArchiveBranch")
	}
}

func fakePublished(e *repairEnv, review bool, prepErr error, fetched string) (*publishedRepair, *[]string) {
	var calls []string
	p := &publishedRepair{
		repo: "o/r", reviewEnabled: review, logger: discardLogger(), snapshot: e.snapshot,
		prepare: func(_ context.Context, _ int, branch string) (string, string, func(), error) {
			calls = append(calls, "prepare:"+branch)
			if prepErr != nil {
				return "", "", nil, prepErr
			}
			return "/w", fetched, func() { calls = append(calls, "release") }, nil
		},
		issue: func(_ context.Context, n int) (*github.Issue, error) {
			calls = append(calls, "issue")
			return &github.Issue{Number: n, Title: "Do X"}, nil
		},
		buildTask: func(*github.Issue) (taskPrompts, error) { return testTask("WORKFLOW PROMPT"), nil },
		newRepairer: func(_, branch, prURL, _ string, _ taskPrompts, _ *slog.Logger) *conflictRepairer {
			r := e.repairer(prURL)
			r.branch = branch
			e.coderBranch, e.publishedBranch = branch, branch
			return r
		},
		draft: func(context.Context, string, string) error {
			calls = append(calls, "draft")
			e.draft = true
			return nil
		},
		newReviewLoop: func(*github.Issue, taskPrompts, string, string, string, *slog.Logger) *reviewLoop {
			calls = append(calls, "review")
			return nil
		},
	}
	return p, &calls
}

func TestPublishedRepairArchivePR(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	p, calls := fakePublished(e, true, nil, publishedSHA(0))
	s := snap("CONFLICTING", "OPEN", publishedSHA(0))
	s.HeadRefName = github.ArchiveBranchName(5)
	s.MilestoneNumber = 5
	action, err := p.repair(context.Background(), s, &prRepairState{})
	if err != nil || action.stop || action.head != publishedSHA(1) {
		t.Fatalf("action=%+v err=%v", action, err)
	}
	got := *calls
	if len(got) != 2 || got[0] != "prepare:spec/archive-milestone-5" || got[1] != "release" {
		t.Fatalf("archive repair calls = %v (no issue lookup, Draft or review expected)", got)
	}
	if len(e.pushes) != 1 {
		t.Fatalf("pushes = %v", e.pushes)
	}
}

func TestPublishedRepairIssuePRRepeatsReview(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	p, calls := fakePublished(e, true, nil, publishedSHA(0))
	action, err := p.repair(context.Background(), snap("CONFLICTING", "OPEN", publishedSHA(0)), &prRepairState{})
	if err != nil || action.head != publishedSHA(1) {
		t.Fatalf("action=%+v err=%v", action, err)
	}
	want := "issue,prepare:feat/issue-7-x,draft,review,release"
	if got := strings.Join(*calls, ","); got != want {
		t.Fatalf("calls = %s, want %s", got, want)
	}
}

func TestPublishedRepairUnsafeOrBusy(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	p, _ := fakePublished(e, false, nil, publishedSHA(4))
	action, err := p.repair(context.Background(), snap("CONFLICTING", "OPEN", publishedSHA(0)), &prRepairState{})
	if err != nil || !action.stop || action.escalate != conflictUnsafe || len(e.coderPrompts) != 0 {
		t.Fatalf("stale fetch: action=%+v err=%v", action, err)
	}

	p, _ = fakePublished(e, false, git.ErrBranchBusy, "")
	if _, err := p.repair(context.Background(), snap("CONFLICTING", "OPEN", publishedSHA(0)), &prRepairState{}); !errors.Is(err, errRepairSkipped) {
		t.Fatalf("busy branch: err = %v", err)
	}

	p, _ = fakePublished(e, false, git.ErrBranchDiverged, "")
	if action, _ := p.repair(context.Background(), snap("CONFLICTING", "OPEN", publishedSHA(0)), &prRepairState{}); action.escalate != conflictLocalDiverged {
		t.Fatalf("diverged branch: action = %+v", action)
	}

	unknown := snap("CONFLICTING", "OPEN", publishedSHA(0))
	unknown.HeadRefName = "feat/no-number"
	if action, _ := p.repair(context.Background(), unknown, &prRepairState{}); action.escalate != conflictIssueUnknown {
		t.Fatalf("unknown issue: action = %+v", action)
	}
	if len(e.coderPrompts) != 0 {
		t.Fatal("unsafe repair ran the coder")
	}
}

func trackedPR(n int, head string, labels ...string) github.PullRequest {
	return github.PullRequest{
		Number: n, URL: "https://github.com/o/r/pull/" + strconv.Itoa(n), HeadRef: "feat/issue-" + strconv.Itoa(n) + "-x",
		HeadSHA: head, HeadRepo: "o/r", BaseRef: "main", DraftKnown: true, Labels: append([]string{"agent:codex"}, labels...),
	}
}

func TestConflictReconcilerResumesReadyPRs(t *testing.T) {
	draft := trackedPR(11, publishedSHA(0))
	draft.Draft = true
	untracked := trackedPR(12, publishedSHA(0))
	untracked.Labels = nil
	foreign := trackedPR(13, publishedSHA(0))
	foreign.HeadRepo = "fork/r"
	prs := []github.PullRequest{
		trackedPR(10, publishedSHA(0)), draft, untracked, foreign,
		trackedPR(14, publishedSHA(0), needsHumanReviewLabel), trackedPR(15, publishedSHA(0)), trackedPR(16, publishedSHA(0)), trackedPR(17, publishedSHA(0), automationStoppedLabel),
	}
	registry := newPRRegistry()
	registry.acquire(prs[5].URL)
	var repaired, reported []string
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: registry,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return prs, nil },
		snapshot: func(_ context.Context, _, url string) (github.PRSnapshot, error) {
			if url == prs[6].URL {
				return idleSnapshot(prs[6], "MERGEABLE"), nil
			}
			return idleSnapshot(prs[0], "CONFLICTING"), nil
		},
		repair: func(_ context.Context, s github.PRSnapshot, _ *prRepairState) (conflictAction, error) {
			repaired = append(repaired, s.URL)
			return conflictAction{head: publishedSHA(1)}, nil
		},
		report: func(_ context.Context, snap github.PRSnapshot, _ escalationReason, _ bool) bool {
			reported = append(reported, snap.URL)
			return true
		},
	}
	res := c.onIdle(context.Background())
	if !res.Changed || res.Failed {
		t.Fatalf("result = %+v", res)
	}
	if len(repaired) != 1 || repaired[0] != prs[0].URL || len(reported) != 0 {
		t.Fatalf("repaired = %v reported = %v, want only #10", repaired, reported)
	}
	if registry.watched(prs[0].URL) {
		t.Fatal("registry not released after repair")
	}

	repaired = nil
	if res := c.onIdle(context.Background()); res.Changed || len(repaired) != 0 {
		t.Fatalf("second pass repaired %v", repaired)
	}
}

func TestConflictReconcilerReportsEscalationAndFailures(t *testing.T) {
	prs := []github.PullRequest{trackedPR(10, publishedSHA(0))}
	var reported []escalationReason
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return prs, nil },
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
			return idleSnapshot(prs[0], "CONFLICTING"), nil
		},
		repair: func(context.Context, github.PRSnapshot, *prRepairState) (conflictAction, error) {
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictRepairsExhausted}, nil
		},
		report: func(_ context.Context, _ github.PRSnapshot, r escalationReason, _ bool) bool {
			reported = append(reported, r)
			return true
		},
	}
	if res := c.onIdle(context.Background()); !res.Failed || len(reported) != 1 {
		t.Fatalf("res=%+v reported=%v", res, reported)
	}

	c.listOpen = func(context.Context) ([]github.PullRequest, error) { return nil, errors.New("rate limited") }
	if res := c.onIdle(context.Background()); !res.Failed || res.Changed {
		t.Fatalf("listing failure: %+v", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res := c.onIdle(ctx); res.Failed {
		t.Fatal("cancellation reported as failure")
	}
}

func TestConflictReconcilerPreservesFailureOnShutdown(t *testing.T) {
	for _, tc := range []struct {
		name        string
		coderErr    error
		earlierFail bool
		wantFailed  bool
		status      store.Status
		stepStatus  string
	}{
		{"canceled repair", context.Canceled, false, false, store.StatusInterrupted, stepStatusCanceled},
		{"completed repair failure", context.DeadlineExceeded, false, true, store.StatusEscalated, stepStatusError},
		{"earlier failure and canceled repair", context.Canceled, true, true, store.StatusInterrupted, stepStatusCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env := startTeleEnv(t, 1, nil)
			head := publishedSHA(0)
			e := newRepairEnv(head, head)
			e.coderErr = tc.coderErr
			e.onCoder = func(context.Context) { cancel() }
			published, _ := fakePublished(e, false, nil, head)
			published.tele = env.tele
			newRepairer := published.newRepairer
			published.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, logger *slog.Logger) *conflictRepairer {
				r := newRepairer(dir, branch, url, subject, prompt, logger)
				r.newCoder = func(int) runner.Coder {
					return gatedCoder{inner: repairCoder{e}, provider: "claude", role: roleConflict}
				}
				return r
			}
			pr := trackedPR(7, head)
			prs := []github.PullRequest{pr}
			if tc.earlierFail {
				prs = append([]github.PullRequest{trackedPR(6, head)}, prs...)
			}
			c := &conflictReconciler{
				repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
				listOpen: func(context.Context) ([]github.PullRequest, error) { return prs, nil },
				snapshot: func(_ context.Context, _, url string) (github.PRSnapshot, error) {
					if url != pr.URL {
						return github.PRSnapshot{}, errors.New("snapshot failed")
					}
					return idleSnapshot(pr, "CONFLICTING"), nil
				},
				repair: published.repair,
				report: func(context.Context, github.PRSnapshot, escalationReason, bool) bool {
					t.Error("attempted to report repair after shutdown")
					return true
				},
			}
			if got := c.onIdle(ctx).Failed; got != tc.wantFailed {
				t.Errorf("idle failed = %v, want %v", got, tc.wantFailed)
			}
			run := runForIssue(t, env.runs(), pr.Number)
			if run.Status != tc.status || len(run.Steps) != 1 || run.Steps[0].Status != tc.stepStatus {
				t.Errorf("status = %s, steps = %v, want %s and step %s", run.Status, run.Steps, tc.status, tc.stepStatus)
			}
			if len(e.pushes) != 0 || c.registry.watched(pr.URL) {
				t.Errorf("pushes = %v, still watched = %v", e.pushes, c.registry.watched(pr.URL))
			}
		})
	}
}

func TestMonitorAdoptsFirstHeadWithoutExpected(t *testing.T) {
	s := &scriptedMonitor{snaps: []github.PRSnapshot{
		snap("MERGEABLE", "OPEN", publishedSHA(0)),
		snap("MERGEABLE", "OPEN", publishedSHA(7)),
		snap("CONFLICTING", "OPEN", publishedSHA(7)),
	}}
	m := s.monitor("")
	if got := m.run(context.Background()); got != monitorEscalated {
		t.Fatalf("outcome = %v", got)
	}
	if s.conflicts != 0 || len(s.reports) != 1 || s.reports[0] != conflictUnsafe {
		t.Fatalf("conflicts=%d reports=%v", s.conflicts, s.reports)
	}
	if m.state.expectedHead != publishedSHA(0) {
		t.Fatalf("head = %s, want first observed", m.state.expectedHead)
	}
}

func TestPublishedRepairBudgetSpansConflictCycles(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	p, _ := fakePublished(e, false, nil, "")
	p.prepare = func(context.Context, int, string) (string, string, func(), error) {
		return "/w", e.head, func() {}, nil
	}
	archive := func() github.PRSnapshot {
		s := snap("CONFLICTING", "OPEN", e.head)
		s.HeadRefName = github.ArchiveBranchName(5)
		s.MilestoneNumber = 5
		return s
	}
	state := &prRepairState{}
	for cycle := 1; cycle <= maxConflictRepairs; cycle++ {
		action, err := p.repair(context.Background(), archive(), state)
		if err != nil || action.stop || action.head != publishedSHA(cycle) {
			t.Fatalf("cycle %d: action=%+v err=%v", cycle, action, err)
		}
		if want := "attempt " + strconv.Itoa(cycle) + "/"; !strings.Contains(e.coderPrompts[cycle-1], want) {
			t.Fatalf("cycle %d prompt lacks %q", cycle, want)
		}
		e.conflicts[e.head] = true
	}
	action, err := p.repair(context.Background(), archive(), state)
	if err != nil || !action.stop || action.escalate != conflictRepairsExhausted {
		t.Fatalf("exhausted cycle: action=%+v err=%v", action, err)
	}
	if len(e.coderPrompts) != maxConflictRepairs {
		t.Fatalf("coder runs = %d, want %d", len(e.coderPrompts), maxConflictRepairs)
	}
}

func TestResolvePublishedConflictVerifiesHeadBeforeDraft(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	e.remoteHead = publishedSHA(5)
	r := e.repairer(testPRURL)
	draft := func(context.Context, string, string) error {
		t.Fatal("externally edited PR returned to Draft")
		return nil
	}
	action := resolvePublishedConflict(context.Background(), discardLogger(), r, true, draft, nil)
	if !action.stop || action.escalate != conflictUnsafe || len(e.coderPrompts) != 0 {
		t.Fatalf("action=%+v coder=%d", action, len(e.coderPrompts))
	}
}

func TestConflictReconcilerRetriesStaleConflictOnSameHead(t *testing.T) {
	prs := []github.PullRequest{trackedPR(10, publishedSHA(0))}
	calls := 0
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return prs, nil },
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
			return idleSnapshot(prs[0], "CONFLICTING"), nil
		},
		repair: func(context.Context, github.PRSnapshot, *prRepairState) (conflictAction, error) {
			calls++
			if calls == 1 {
				return conflictAction{}, nil
			}
			return conflictAction{head: publishedSHA(1)}, nil
		},
	}
	if res := c.onIdle(context.Background()); res.Changed || res.Failed {
		t.Fatalf("stale pass: %+v", res)
	}
	if res := c.onIdle(context.Background()); !res.Changed || calls != 2 {
		t.Fatalf("real conflict pass: res=%+v calls=%d", res, calls)
	}
	if res := c.onIdle(context.Background()); res.Changed || calls != 2 {
		t.Fatalf("handled head repaired again: res=%+v calls=%d", res, calls)
	}
}

func TestConflictReconcilerRereadsUnknownMergeability(t *testing.T) {
	prs := []github.PullRequest{trackedPR(10, publishedSHA(0))}
	reads := 0
	results := []string{"UNKNOWN", "UNKNOWN", "CONFLICTING"}
	var sleeps []time.Duration
	repaired := 0
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(), unknownRetry: time.Second,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return prs, nil },
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) {
			m := results[len(results)-1]
			if reads < len(results) {
				m = results[reads]
			}
			reads++
			return idleSnapshot(prs[0], m), nil
		},
		repair: func(context.Context, github.PRSnapshot, *prRepairState) (conflictAction, error) {
			repaired++
			return conflictAction{head: publishedSHA(1)}, nil
		},
		sleep: func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return ctx.Err()
		},
	}
	if res := c.onIdle(context.Background()); !res.Changed || repaired != 1 || reads != 3 {
		t.Fatalf("res=%+v repaired=%d reads=%d", res, repaired, reads)
	}
	if len(sleeps) != 2 || sleeps[0] != time.Second || sleeps[1] != 2*time.Second {
		t.Fatalf("sleeps = %v", sleeps)
	}

	reads, repaired = 0, 0
	results = []string{"UNKNOWN"}
	c.attempted = nil
	if res := c.onIdle(context.Background()); res.Changed || repaired != 0 || reads != reconcileUnknownReads {
		t.Fatalf("res=%+v repaired=%d reads=%d", res, repaired, reads)
	}

	reads = 0
	merged := idleSnapshot(prs[0], "UNKNOWN")
	merged.State = "MERGED"
	merged.Merged = true
	c.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		reads++
		return merged, nil
	}
	if res := c.onIdle(context.Background()); res.Changed || repaired != 0 || reads != 1 {
		t.Fatalf("merged: res=%+v repaired=%d reads=%d", res, repaired, reads)
	}
}

func TestPublishedRepairLaunchApproval(t *testing.T) {
	for _, mode := range []string{"approved", "revoked", "archive"} {
		t.Run(mode, func(t *testing.T) {
			e := newRepairEnv(publishedSHA(0), publishedSHA(0))
			p, _ := fakePublished(e, true, nil, publishedSHA(0))
			s := snap("CONFLICTING", "OPEN", publishedSHA(0))
			s.HeadRefName = "work/issue-351-44e2d187856f6cde"
			want := github.Issue{Number: 351, Title: "Current title", Body: "Current requirements"}
			p.issue = func(_ context.Context, n int) (*github.Issue, error) {
				if n != 351 {
					t.Fatalf("loaded issue %d", n)
				}
				return &want, nil
			}
			if mode == "archive" {
				s.HeadRefName = github.ArchiveBranchName(5)
				s.MilestoneNumber = 5
				want = github.Issue{}
			}
			gate := newProviderGate(nil, nil, false, "codex", discardLogger())
			checks := 0
			gate.authorize = func(_ context.Context, got github.Issue) error {
				checks++
				if got.Number != want.Number || got.Title != want.Title || got.Body != want.Body {
					t.Fatalf("unexpected launch issue %+v", got)
				}
				if got.Number == 0 || mode == "revoked" {
					return errors.New("approval denied")
				}
				return nil
			}
			build := p.newRepairer
			p.newRepairer = func(dir, branch, url, subject string, workflow taskPrompts, logger *slog.Logger) *conflictRepairer {
				r := build(dir, branch, url, subject, workflow, logger)
				r.newCoder = func(int) runner.Coder {
					return gatedCoder{gate: gate, inner: repairCoder{e}, provider: "codex", role: roleConflict}
				}
				return r
			}
			ctx := context.WithValue(context.Background(), launchIssueKey{}, github.Issue{Number: 99})
			action, err := p.repair(ctx, s, &prRepairState{})
			if checks != 1 {
				t.Fatalf("checks=%d action=%+v err=%v", checks, action, err)
			}
			if mode == "approved" {
				if err != nil || action.head != publishedSHA(1) {
					t.Fatalf("action=%+v err=%v", action, err)
				}
			} else if len(e.coderPrompts) != 0 || len(e.pushes) != 0 {
				t.Fatal("denied repair ran coder or pushed")
			}
		})
	}
}

func TestPublishedRepairTerminalOutranksEarlierWriteBlock(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  monitorOutcome
	}{{"MERGED", monitorMerged}, {"CLOSED", monitorClosed}} {
		t.Run(tc.state, func(t *testing.T) {
			head := publishedSHA(0)
			e := newRepairEnv(head, head)
			p, _ := fakePublished(e, false, nil, head)
			p.attributed = true
			s := snap("CONFLICTING", "OPEN", head)
			s.Labels = []string{"agent:codex"}
			build := p.newRepairer
			p.newRepairer = func(dir, branch, url, subject string, prompt taskPrompts, l *slog.Logger) *conflictRepairer {
				r := build(dir, branch, url, subject, prompt, l)
				r.failure = prWriteBlocked
				r.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
					ended := s
					ended.State = tc.state
					return ended, nil
				}
				return r
			}
			a, err := p.repair(context.Background(), s, &prRepairState{})
			if err != nil || !a.stop || a.outcome != tc.want || a.escalate != "" || len(e.pushes) != 0 || len(e.coderPrompts) != 0 {
				t.Fatalf("action %+v, error %v, calls %v", a, err, e.actions)
			}
		})
	}
}
