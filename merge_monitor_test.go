package main

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

const testPRURL = "https://github.com/o/r/pull/9"

func snap(mergeable, state, head string) runner.PRSnapshot {
	return runner.PRSnapshot{
		URL: testPRURL, Number: 9, State: state, SameRepo: true, BaseRefName: "main",
		HeadRefName: "feat/issue-7-x", HeadSHA: head, Mergeable: mergeable,
	}
}

// scriptedMonitor returns a monitor reading snapshots in order (the last one
// repeats) and recording sleeps, reports and conflict calls.
type scriptedMonitor struct {
	snaps     []runner.PRSnapshot
	errs      []error
	reads     int
	sleeps    []time.Duration
	reports   []escalationReason
	conflicts int
	action    func(n int, s runner.PRSnapshot) conflictAction
}

func (s *scriptedMonitor) monitor(expected string) *mergeMonitor {
	m := &mergeMonitor{
		repo: "o/r", prURL: testPRURL, branch: "feat/issue-7-x", poll: time.Minute,
		minRetry: time.Second, logger: discardLogger(),
		snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) {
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
		onConflict: func(_ context.Context, sn runner.PRSnapshot) conflictAction {
			s.conflicts++
			if s.action == nil {
				return conflictAction{}
			}
			return s.action(s.conflicts, sn)
		},
		report: func(_ context.Context, r escalationReason) { s.reports = append(s.reports, r) },
		sleep: func(ctx context.Context, d time.Duration) error {
			s.sleeps = append(s.sleeps, d)
			return ctx.Err()
		},
	}
	if expected != "" {
		m.expectedHead = func(context.Context) (string, error) { return expected, nil }
	}
	return m
}

func TestMonitorRetriesUnknownAndErrorsWithoutRepair(t *testing.T) {
	head := publishedSHA(0)
	s := &scriptedMonitor{
		snaps: []runner.PRSnapshot{{}, snap("UNKNOWN", "OPEN", head), snap("UNKNOWN", "OPEN", head),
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
	// A closed PR that also reports a conflict is closed, not repaired.
	s := &scriptedMonitor{snaps: []runner.PRSnapshot{snap("CONFLICTING", "CLOSED", publishedSHA(0))}}
	if got := s.monitor("").run(context.Background()); got != monitorClosed || s.conflicts != 0 {
		t.Fatalf("outcome=%v conflicts=%d", got, s.conflicts)
	}
	merged := snap("CONFLICTING", "OPEN", publishedSHA(0))
	merged.Merged = true
	s = &scriptedMonitor{snaps: []runner.PRSnapshot{merged}}
	if got := s.monitor("").run(context.Background()); got != monitorMerged || s.conflicts != 0 {
		t.Fatalf("outcome=%v conflicts=%d", got, s.conflicts)
	}
}

func TestMonitorRepairsConflictAtFactoryHead(t *testing.T) {
	s := &scriptedMonitor{
		snaps: []runner.PRSnapshot{snap("CONFLICTING", "OPEN", publishedSHA(0)), snap("UNKNOWN", "OPEN", publishedSHA(1)),
			snap("MERGEABLE", "OPEN", publishedSHA(1)), snap("", "MERGED", publishedSHA(1))},
		action: func(int, runner.PRSnapshot) conflictAction { return conflictAction{head: publishedSHA(1)} },
	}
	m := s.monitor("")
	if got := m.run(context.Background()); got != monitorMerged {
		t.Fatalf("outcome = %v", got)
	}
	if s.conflicts != 1 || m.head != publishedSHA(1) {
		t.Fatalf("conflicts=%d head=%s", s.conflicts, m.head)
	}
}

func TestMonitorExternalHeadChangeStopsWrites(t *testing.T) {
	s := &scriptedMonitor{snaps: []runner.PRSnapshot{snap("CONFLICTING", "OPEN", publishedSHA(5))}}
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
	s := &scriptedMonitor{snaps: []runner.PRSnapshot{cross}}
	if got := s.monitor("").run(context.Background()); got != monitorEscalated || s.conflicts != 0 {
		t.Fatalf("outcome=%v conflicts=%d", got, s.conflicts)
	}
}

func TestMonitorHumanHandoffStaysPaused(t *testing.T) {
	paused := snap("CONFLICTING", "OPEN", publishedSHA(0))
	paused.Labels = []string{needsHumanReviewLabel}
	s := &scriptedMonitor{snaps: []runner.PRSnapshot{paused, paused, snap("", "MERGED", publishedSHA(3))}}
	if got := s.monitor(publishedSHA(0)).run(context.Background()); got != monitorMerged {
		t.Fatalf("outcome = %v", got)
	}
	if s.conflicts != 0 || len(s.reports) != 0 {
		t.Fatalf("handed-off PR was repaired: conflicts=%d reports=%v", s.conflicts, s.reports)
	}
}

func TestMonitorEscalationAndCancellation(t *testing.T) {
	s := &scriptedMonitor{
		snaps: []runner.PRSnapshot{snap("CONFLICTING", "OPEN", publishedSHA(0))},
		action: func(int, runner.PRSnapshot) conflictAction {
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictRepairsExhausted}
		},
	}
	if got := s.monitor("").run(context.Background()); got != monitorEscalated ||
		len(s.reports) != 1 || s.reports[0] != conflictRepairsExhausted {
		t.Fatalf("outcome=%v reports=%v", got, s.reports)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s = &scriptedMonitor{snaps: []runner.PRSnapshot{snap("MERGEABLE", "OPEN", publishedSHA(0))}}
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
	for o, want := range map[monitorOutcome]runner.PROutcome{
		monitorMerged: runner.PRMerged, monitorCanceled: runner.PRCanceled,
		monitorClosed: runner.PRClosed, monitorEscalated: runner.PRClosed, monitorHandoff: runner.PRClosed,
	} {
		if got := o.toPROutcome(); got != want {
			t.Errorf("%v -> %v, want %v", o, got, want)
		}
	}
}

func TestPRRegistryDeduplicates(t *testing.T) {
	r := newPRRegistry()
	if !r.acquire(testPRURL) || r.acquire("https://github.com/O/R/pull/9") {
		t.Fatal("same PR acquired twice")
	}
	if !r.watched(testPRURL) {
		t.Fatal("not watched")
	}
	r.release(testPRURL)
	if r.watched(testPRURL) || !r.acquire(testPRURL) {
		t.Fatal("release did not clear")
	}
}

// TestResolvePublishedConflictAfterApproval covers a Ready, approved PR that
// becomes conflicting: it returns to Draft, the coder repairs, the host
// pushes and the configured review runs again before Ready.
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
		return nil
	}
	e.onCoder = func(context.Context) { order = append(order, "coder") }
	ready := snap("CONFLICTING", "OPEN", publishedSHA(0))

	action := resolvePublishedConflict(context.Background(), discardLogger(), r, ready, true, draft, func() *reviewLoop { return l })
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

func TestResolvePublishedConflictWithoutReview(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer(testPRURL)
	draft := func(context.Context, string, string) error {
		t.Fatal("PR returned to Draft without configured review")
		return nil
	}
	action := resolvePublishedConflict(context.Background(), discardLogger(), r, snap("CONFLICTING", "OPEN", publishedSHA(0)), false, draft,
		func() *reviewLoop { t.Fatal("review loop without review"); return nil })
	if action.stop || action.head != publishedSHA(1) || len(e.pushes) != 1 {
		t.Fatalf("action=%+v pushes=%v", action, e.pushes)
	}
}

func TestResolvePublishedConflictDraftFailure(t *testing.T) {
	e := newRepairEnv(publishedSHA(0), publishedSHA(0))
	r := e.repairer(testPRURL)
	draft := func(context.Context, string, string) error { return errors.New("forbidden") }
	action := resolvePublishedConflict(context.Background(), discardLogger(), r, snap("CONFLICTING", "OPEN", publishedSHA(0)), true, draft, nil)
	if !action.stop || action.escalate != conflictDraftFailed || len(e.coderPrompts) != 0 {
		t.Fatalf("action=%+v coder=%d", action, len(e.coderPrompts))
	}
}

func TestResolvePublishedConflictStaleGitHubConflict(t *testing.T) {
	e := newRepairEnv(publishedSHA(0)) // local check is clean
	action := resolvePublishedConflict(context.Background(), discardLogger(), e.repairer(testPRURL),
		snap("CONFLICTING", "OPEN", publishedSHA(0)), true, nil, nil)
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

// fakePublished builds a publishedRepair around a repairEnv.
func fakePublished(e *repairEnv, review bool, prepErr error, fetched string) (*publishedRepair, *[]string) {
	var calls []string
	p := &publishedRepair{
		repo: "o/r", reviewEnabled: review, logger: discardLogger(),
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
		workflowPrompt: func(*github.Issue) (string, error) { return "WORKFLOW PROMPT", nil },
		newRepairer: func(_, branch, prURL, _, _ string, _ *slog.Logger) *conflictRepairer {
			r := e.repairer(prURL)
			r.branch = branch
			e.coderBranch = branch
			return r
		},
		draft: func(context.Context, string, string) error {
			calls = append(calls, "draft")
			return nil
		},
		newReviewLoop: func(*github.Issue, string, string, string, string, *slog.Logger) *reviewLoop {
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
	action, err := p.repair(context.Background(), s)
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
	action, err := p.repair(context.Background(), snap("CONFLICTING", "OPEN", publishedSHA(0)))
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
	action, err := p.repair(context.Background(), snap("CONFLICTING", "OPEN", publishedSHA(0)))
	if err != nil || !action.stop || action.escalate != conflictUnsafe || len(e.coderPrompts) != 0 {
		t.Fatalf("stale fetch: action=%+v err=%v", action, err)
	}

	p, _ = fakePublished(e, false, git.ErrBranchBusy, "")
	if _, err := p.repair(context.Background(), snap("CONFLICTING", "OPEN", publishedSHA(0))); !errors.Is(err, errRepairSkipped) {
		t.Fatalf("busy branch: err = %v", err)
	}

	p, _ = fakePublished(e, false, git.ErrBranchDiverged, "")
	if action, _ := p.repair(context.Background(), snap("CONFLICTING", "OPEN", publishedSHA(0))); action.escalate != conflictUnsafe {
		t.Fatalf("diverged branch: action = %+v", action)
	}

	unknown := snap("CONFLICTING", "OPEN", publishedSHA(0))
	unknown.HeadRefName = "feat/no-number"
	if action, _ := p.repair(context.Background(), unknown); action.escalate != conflictUnsafe {
		t.Fatalf("unknown issue: action = %+v", action)
	}
	if len(e.coderPrompts) != 0 {
		t.Fatal("unsafe repair ran the coder")
	}
}

func trackedPR(n int, head string, labels ...string) github.PullRequest {
	return github.PullRequest{
		Number: n, URL: "https://github.com/o/r/pull/" + strconv.Itoa(n), HeadRef: "feat/issue-" + strconv.Itoa(n) + "-x",
		HeadSHA: head, HeadRepo: "o/r", BaseRef: "main", Labels: append([]string{"agent:codex"}, labels...),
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
		trackedPR(14, publishedSHA(0), needsHumanReviewLabel), trackedPR(15, publishedSHA(0)), trackedPR(16, publishedSHA(0)),
	}
	registry := newPRRegistry()
	registry.acquire(prs[5].URL) // #15 is watched by an active worker
	var repaired, reported []string
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: registry,
		listOpen: func(context.Context) ([]github.PullRequest, error) { return prs, nil },
		snapshot: func(_ context.Context, _, url string) (runner.PRSnapshot, error) {
			s := snap("CONFLICTING", "OPEN", publishedSHA(0))
			s.URL = url
			if url == prs[6].URL {
				s.Mergeable = "MERGEABLE"
			}
			return s, nil
		},
		repair: func(_ context.Context, s runner.PRSnapshot) (conflictAction, error) {
			repaired = append(repaired, s.URL)
			return conflictAction{head: publishedSHA(1)}, nil
		},
		report: func(_ context.Context, url string, _ escalationReason) { reported = append(reported, url) },
	}
	res := c.onIdle(context.Background())
	if !res.changed || res.failed {
		t.Fatalf("result = %+v", res)
	}
	if len(repaired) != 1 || repaired[0] != prs[0].URL || len(reported) != 0 {
		t.Fatalf("repaired = %v reported = %v, want only #10", repaired, reported)
	}
	if registry.watched(prs[0].URL) {
		t.Fatal("registry not released after repair")
	}

	// The same head is not attempted twice.
	repaired = nil
	if res := c.onIdle(context.Background()); res.changed || len(repaired) != 0 {
		t.Fatalf("second pass repaired %v", repaired)
	}
}

func TestConflictReconcilerReportsEscalationAndFailures(t *testing.T) {
	prs := []github.PullRequest{trackedPR(10, publishedSHA(0))}
	var reported []escalationReason
	c := &conflictReconciler{
		repo: "o/r", logger: discardLogger(), registry: newPRRegistry(),
		listOpen: func(context.Context) ([]github.PullRequest, error) { return prs, nil },
		snapshot: func(context.Context, string, string) (runner.PRSnapshot, error) {
			return snap("CONFLICTING", "OPEN", publishedSHA(0)), nil
		},
		repair: func(context.Context, runner.PRSnapshot) (conflictAction, error) {
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictRepairsExhausted}, nil
		},
		report: func(_ context.Context, _ string, r escalationReason) { reported = append(reported, r) },
	}
	if res := c.onIdle(context.Background()); !res.failed || len(reported) != 1 {
		t.Fatalf("res=%+v reported=%v", res, reported)
	}

	c.listOpen = func(context.Context) ([]github.PullRequest, error) { return nil, errors.New("rate limited") }
	if res := c.onIdle(context.Background()); !res.failed || res.changed {
		t.Fatalf("listing failure: %+v", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res := c.onIdle(ctx); res.failed {
		t.Fatal("cancellation reported as failure")
	}
}

func TestCombineIdle(t *testing.T) {
	calls := 0
	step := func(r idleResult) func(context.Context) idleResult {
		return func(context.Context) idleResult { calls++; return r }
	}
	got := combineIdle(step(idleResult{changed: true}), step(idleResult{failed: true}))(context.Background())
	if !got.changed || !got.failed || calls != 2 {
		t.Fatalf("got=%+v calls=%d", got, calls)
	}
}
