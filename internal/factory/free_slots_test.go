package factory

import (
	"context"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

func TestFreeSlotBlockers(t *testing.T) {
	issues := map[int]issueClaim{
		1: {watch: readypr.WatchReady, slot: 1},
		2: {watch: readypr.WatchReady},
		3: {watch: readypr.WatchDraft},
		4: {watch: readypr.WatchUnknown},
		5: {pr: readypr.Identify("o/r", 15), slot: 2},
	}
	for _, tc := range []struct {
		name       string
		groups     [][]string
		incomplete bool
		want       string
	}{
		{"empty", nil, false, "no_tasks"},
		{"in slot", [][]string{{"#1"}}, false, "blocked_by_merge"},
		{"released", [][]string{{"#2"}}, false, "blocked_by_merge"},
		{"draft", [][]string{{"#3"}}, false, "blocked"},
		{"unread", [][]string{{"#4"}}, false, "unknown"},
		{"unwatched PR", [][]string{{"#5"}}, false, "blocked"},
		{"issue only", [][]string{{"#6"}}, false, "blocked"},
		{"other repository", [][]string{{"other/repo#1"}}, false, "blocked"},
		{"both ready", [][]string{{"#1", "#2"}}, false, "blocked_by_merge"},
		{"one draft", [][]string{{"#1", "#3"}}, false, "blocked"},
		{"one foreign", [][]string{{"other/repo#2", "#1"}}, false, "blocked"},
		{"one unwatched", [][]string{{"#1", "#5"}}, false, "blocked"},
		{"one issue only", [][]string{{"#1", "#6"}}, false, "blocked"},
		{"one unread", [][]string{{"#4", "#1"}}, false, "unknown"},
		{"unread and draft", [][]string{{"#4", "#3"}}, false, "blocked"},
		{"merge before unread and blocked", [][]string{{"#4"}, {"#2"}, {"#3"}}, true, "blocked_by_merge"},
		{"incomplete before blocked", [][]string{{"#6"}}, true, "unknown"},
		{"unread before blocked", [][]string{{"#3"}, {"#4"}}, false, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := discovery{blockers: tc.groups, incomplete: tc.incomplete}
			if got := d.reason(issues); got != tc.want {
				t.Errorf("reason = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestFreeSlotDiscovery(t *testing.T) {
	gh := &fakeGitHub{}
	p := newTestPool(gh, 2, false, nil)
	run := poolRun{claims: newSlotClaims(2), cooldowns: map[int]time.Time{3: time.Now().Add(time.Hour)}}
	var reason string
	run.claims.freeSlots.report = func(r string) { reason = r }
	src := &fakeSource{}
	var approval, blockers, verify error
	src.blockers = func(context.Context, github.Issue, map[int]bool) ([]string, string, error) { return nil, "", blockers }
	src.state = func(context.Context, int) (int, bool, error) { return 0, true, verify }
	p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		return SelectIssues(ctx, src, SelectOptions{
			Logger: p.Logger, Exclude: exclude, RequiredLabel: "work", Merged: map[int]int{},
			Approve: func(context.Context, github.Issue) error { return approval },
		}, limit)
	}
	ctx := context.Background()
	check := func(want string, ok bool, calls ...string) {
		t.Helper()
		src.calls = nil
		if n, complete := p.dispatch(ctx, ctx, p.Logger, time.Now(), &run, nil); n != 0 || complete != ok || reason != want || !slices.Equal(src.calls, calls) {
			t.Fatalf("dispatch = %d, %v, %s, calls %v; want 0, %v, %s, calls %v", n, complete, reason, src.calls, ok, want, calls)
		}
	}
	p.observeGate(run.claims)
	if reason != "unknown" {
		t.Fatalf("before discovery: %s", reason)
	}
	src.issues = []github.Issue{
		labeled(1, "", "work", "type:feature", github.ApprovalLabel),
		labeled(2, "", github.ApprovalLabel),
		labeled(3, "", "work", github.ApprovalLabel),
		labeled(4, "", "work"),
		labeled(5, "", "work", github.ApprovalLabel),
	}
	gh.claims = []github.OpenPRClaim{openPR(20, 5)}
	check("no_tasks", true, "list")
	gh.claimErr = github.ErrIncomplete
	check("unknown", false)
	gh.claimErr = nil
	check("no_tasks", true, "list")
	src.listErr = github.ErrIncomplete
	check("unknown", false, "list")
	src.listErr = nil
	gh.claims = nil
	approval = github.ErrApprovalRefused
	check("no_tasks", true, "list")
	approval = github.ErrIncomplete
	check("unknown", true, "list")
	approval = nil
	blockers = github.ErrIncomplete
	check("unknown", true, "list", "blockers 5")
	blockers = nil
	verify = github.ErrIncomplete
	check("unknown", true, "list", "blockers 5", "verify 5")
}

func TestFreeSlotWatcherChangesAtDiscovery(t *testing.T) {
	for _, mode := range []string{"occupied", "released"} {
		t.Run(mode, func(t *testing.T) {
			released := mode == "released"
			ctx := context.Background()
			s := newSlotClaims(2)
			run := poolRun{claims: s, watchers: readyWatchers{claims: s}}
			gh := &fakeGitHub{claims: []github.OpenPRClaim{openPR(9, 1)}}
			p := newTestPool(gh, 2, false, nil)
			var reports []string
			s.freeSlots.report = func(reason string) { reports = append(reports, reason) }
			src := &fakeSource{issues: []github.Issue{labeled(1, ""), labeled(2, "Blocked by #1")}, blockers: bodyBlockers}
			p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				return SelectIssues(ctx, src, SelectOptions{Logger: p.Logger, Exclude: exclude}, limit)
			}
			owner := s.reserve(1, 1, 0, false, readypr.Identity{})
			var state readypr.WatchState
			var reads int
			read := func(ctx context.Context) {
				reads++
				readypr.ReportWatch(ctx, state)
			}
			if released {
				m := &testReadyMonitor{observe: func(ctx context.Context) readypr.Observation {
					reads++
					readypr.ReportWatch(ctx, state)
					return readypr.Observation{}
				}}
				p.finish(&run, claimCompletion{pr: readypr.Identify("o/r", 9), owner: owner, monitor: m}, p.Logger, time.Now)
				read = func(ctx context.Context) { run.watchers.poll(ctx, p.Logger, time.Now) }
			}
			check := func(want string) {
				t.Helper()
				src.calls = nil
				if n, ok := p.dispatch(ctx, ctx, p.Logger, time.Now(), &run, nil); n != 0 || !ok || reports[len(reports)-1] != want || !slices.Equal(src.calls, []string{"list", "blockers 2"}) {
					t.Fatalf("dispatch %d, %v, reasons %v, calls %v; want %s", n, ok, reports, src.calls, want)
				}
			}
			worker := func(ctx context.Context) WorkResult {
				if !released {
					readypr.ReportWatch(ctx, readypr.WatchUnknown)
				}
				check("unknown")
				state = readypr.WatchReady
				read(ctx)
				check("blocked_by_merge")
				state = readypr.WatchDraft
				read(ctx)
				if reports[len(reports)-1] != "blocked_by_merge" {
					t.Fatalf("reason changed before discovery: %v", reports)
				}
				check("blocked")
				return WorkCanceled
			}
			if released {
				worker(ctx)
			} else {
				s.runWorker(ctx, owner, make(chan claimCompletion, 1), worker)
			}
			if reads != 2 || gh.claimCall != 3 {
				t.Fatalf("snapshot reads %d, claim reads %d", reads, gh.claimCall)
			}
		})
	}
}

func TestFreeSlotLimitAndSelectionCalls(t *testing.T) {
	gh := &fakeGitHub{claims: []github.OpenPRClaim{openPR(12, 1)}}
	ctx := context.Background()
	p := newTestPool(gh, 3, false, func(context.Context, int, github.Issue, func(string)) WorkResult { return WorkFailed })
	p.MaxOpenIssuePRs = 2
	run := poolRun{claims: newSlotClaims(3), cooldowns: map[int]time.Time{}}
	var reason string
	run.claims.freeSlots.report = func(r string) { reason = r }
	owner := run.claims.reserve(1, 0, 0, false, readypr.Identify("o/r", 12))
	readypr.ReportWatch(run.claims.watchContext(ctx, owner), readypr.WatchReady)
	src := &fakeSource{issues: []github.Issue{labeled(4, ""), labeled(3, ""), labeled(2, "Blocked by #1"), labeled(1, "")}, blockers: bodyBlockers}
	p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		return SelectIssues(ctx, src, SelectOptions{Exclude: exclude, Merged: map[int]int{}, Logger: p.Logger}, limit)
	}
	done := make(chan claimCompletion, 1)
	if n, ok := p.dispatch(ctx, ctx, p.Logger, time.Now(), &run, done); n != 1 || !ok || reason != "pr_limit" {
		t.Fatalf("dispatched %d, %v, reason %s", n, ok, reason)
	}
	event := <-done
	if n, ok := p.dispatch(ctx, ctx, p.Logger, time.Now(), &run, done); n != 0 || !ok || reason != "pr_limit" {
		t.Fatalf("at capacity: %d, %v, reason %s", n, ok, reason)
	}
	if event.owner.issue != 3 || gh.claimCall != 2 || !slices.Equal(src.calls, []string{"list", "blockers 2", "blockers 3", "verify 3"}) {
		t.Fatalf("selected %d, claim calls %d, reads %v", event.owner.issue, gh.claimCall, src.calls)
	}
	gate := newFakeGate(false)
	p.Gate = gate
	p.observeGate(run.claims)
	if reason != "paused" {
		t.Fatalf("at capacity with provider paused: %s", reason)
	}
	gate.resume()
	p.observeGate(run.claims)
	if reason != "pr_limit" {
		t.Fatalf("at capacity after resume: %s", reason)
	}
	p.finish(&run, event, p.Logger, time.Now)
	if reason != "blocked_by_merge" {
		t.Fatalf("after reservation released: %s", reason)
	}
}

func TestFreeSlotLimitDuringRecovery(t *testing.T) {
	ctx := context.Background()
	gh := &fakeGitHub{claims: []github.OpenPRClaim{openPR(12, 1)}}
	p := newTestPool(gh, 3, false, nil)
	p.MaxOpenIssuePRs = 1
	run := poolRun{claims: newSlotClaims(3), recovery: &readyRecovery{}}
	var reason string
	run.claims.freeSlots.report = func(r string) { reason = r }
	p.RecoverReady = func(context.Context, github.OpenPRClaim) (*readypr.Recovered, error) {
		if reason != "pr_limit" {
			t.Fatalf("during recovery: %s", reason)
		}
		return &readypr.Recovered{Issue: github.Issue{Number: 1}, Monitor: &testReadyMonitor{
			observe: func(context.Context) readypr.Observation { return readypr.Observation{Terminal: readypr.Merged} },
			finish:  func(readypr.Outcome) {},
		}}, nil
	}
	if p.recoverReady(ctx, &run, p.Logger, time.Now); run.recovery.pending() {
		t.Fatal("recovery did not finish")
	}
	event := run.watchers.poll(ctx, p.Logger, time.Now)
	p.finish(&run, *event, p.Logger, time.Now)
	if reason != "unknown" || gh.claimCall != 1 || gh.fetches != 0 {
		t.Fatalf("before first selection: %s, calls %d and %d", reason, gh.claimCall, gh.fetches)
	}
}

func TestFreeSlotOnceSkipsReporting(t *testing.T) {
	p := newTestPool(&fakeGitHub{}, 1, true, nil)
	p.OnFreeSlotReason = func(r string) { t.Errorf("once reported %q", r) }
	p.Run(context.Background())
}

func TestFreeSlotLimitAfterFailedClaimsRead(t *testing.T) {
	ctx := context.Background()
	gh := &fakeGitHub{claims: []github.OpenPRClaim{openPR(12, 1)}}
	p := newTestPool(gh, 3, false, nil)
	p.MaxOpenIssuePRs = 1
	run := poolRun{claims: newSlotClaims(3)}
	var reason string
	run.claims.freeSlots.report = func(r string) { reason = r }
	owner := run.claims.reserve(1, 0, 0, false, readypr.Identify("o/r", 12))
	if n, ok := p.dispatch(ctx, ctx, p.Logger, time.Now(), &run, nil); n != 0 || !ok || reason != "pr_limit" {
		t.Fatalf("at capacity: %d, %v, reason %s", n, ok, reason)
	}
	gh.claimErr = github.ErrIncomplete
	if n, ok := p.dispatch(ctx, ctx, p.Logger, time.Now(), &run, nil); n != 0 || ok || reason != "pr_limit" {
		t.Fatalf("failed read: %d, %v, reason %s", n, ok, reason)
	}
	run.claims.retire(owner, false)
	if reason != "unknown" {
		t.Fatalf("after local claim retired: %s", reason)
	}
}

func TestFreeSlotRecoveredWatcher(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gh := &fakeGitHub{claims: []github.OpenPRClaim{openPR(12, 1)}}
	p := newTestPool(gh, 3, false, nil)
	p.MaxOpenIssuePRs = 2
	p.Poll = 0
	var reason string
	p.OnFreeSlotReason = func(r string) { reason = r }
	src := &fakeSource{issues: []github.Issue{labeled(1, ""), labeled(2, "Blocked by #1")}, blockers: bodyBlockers}
	p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		return SelectIssues(ctx, src, SelectOptions{Logger: p.Logger, Exclude: exclude}, limit)
	}
	var reasons []string
	var observations int
	monitor := &testReadyMonitor{
		observe: func(ctx context.Context) readypr.Observation {
			observations++
			switch observations {
			case 1:
				return readypr.Observation{Err: github.ErrIncomplete}
			case 2:
				reasons = append(reasons, reason)
				readypr.ReportWatch(ctx, readypr.WatchReady)
			default:
				reasons = append(reasons, reason)
				cancel()
			}
			return readypr.Observation{}
		},
		finish: func(readypr.Outcome) {},
	}
	p.RecoverReady = func(context.Context, github.OpenPRClaim) (*readypr.Recovered, error) {
		return &readypr.Recovered{Issue: github.Issue{Number: 1}, Monitor: monitor}, nil
	}
	p.Run(ctx)
	if !slices.Equal(reasons, []string{"unknown", "blocked_by_merge"}) || !slices.Equal(src.calls, []string{"list", "blockers 2", "list", "blockers 2"}) {
		t.Fatalf("reasons %v, calls %v", reasons, src.calls)
	}
}
