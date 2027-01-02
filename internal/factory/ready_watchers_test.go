package factory

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

type testReadyMonitor struct {
	observe func(context.Context) readypr.Observation
	repair  func(context.Context, int, readypr.Repair) readypr.Outcome
	finish  func(readypr.Outcome)
	assign  func(int)
	ready   func() (bool, time.Time)
}

func (m *testReadyMonitor) Observe(ctx context.Context) readypr.Observation { return m.observe(ctx) }
func (m *testReadyMonitor) Repair(ctx context.Context, slot int, request readypr.Repair) readypr.Outcome {
	return m.repair(ctx, slot, request)
}
func (m *testReadyMonitor) CoderReady() (bool, time.Time) {
	if m.ready == nil {
		return true, time.Time{}
	}
	return m.ready()
}
func (m *testReadyMonitor) Assign(slot int) {
	if m.assign != nil {
		m.assign(slot)
	}
}
func (m *testReadyMonitor) Finish(outcome readypr.Outcome) { m.finish(outcome) }

func TestReadyResult(t *testing.T) {
	for _, tc := range []struct {
		outcome readypr.Outcome
		want    WorkResult
	}{
		{readypr.Merged, WorkMerged},
		{readypr.Closed, WorkFailed},
		{readypr.Canceled, WorkCanceled},
		{readypr.HandedOff, WorkHandoff},
		{readypr.Escalated, WorkEscalated},
	} {
		t.Run(string(tc.outcome), func(t *testing.T) {
			if got := readyResult(tc.outcome); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestRepairQuarantineKeepsSlotOccupied(t *testing.T) {
	ctx := context.Background()
	run := poolRun{claims: newSlotClaims(1)}
	var stopped error
	run.claims.stopDispatch = func(err error) { stopped = err }
	pr := readypr.Identify("o/r", 9)
	owner := run.claims.reserve(7, 1, 0, false, pr)
	retained := errors.New("retained checkout")
	monitor := &testReadyMonitor{
		observe: func(context.Context) readypr.Observation {
			return readypr.Observation{Repair: readypr.Repair{Head: "current", Conflict: true}}
		},
		repair: func(ctx context.Context, _ int, _ readypr.Repair) readypr.Outcome {
			if h := readypr.FromContext(ctx); h != nil && h.Quarantine != nil {
				h.Quarantine(retained)
			}
			return readypr.Escalated
		},
		finish: func(readypr.Outcome) {},
	}
	p := Pool{}
	logger := discardLogger()
	p.finish(&run, claimCompletion{pr: pr, owner: owner, monitor: monitor}, logger, time.Now)
	run.watchers.poll(ctx, logger, time.Now)
	done := make(chan claimCompletion, 1)
	if !p.admitRepair(ctx, ctx, &run, logger, time.Now, done) {
		t.Fatal("repair was not admitted")
	}
	event := <-done
	claim := run.claims.issues[owner.issue]
	if !claim.quarantined || claim.owner != event.owner || !errors.Is(stopped, retained) {
		t.Fatalf("repair claim %+v, dispatch stopped with %v", claim, stopped)
	}
	p.finish(&run, event, logger, time.Now)
	if run.claims.free() != 0 {
		t.Fatal("retiring the claim freed the quarantined slot")
	}
}

func TestWatcherRotationAndDeadlines(t *testing.T) {
	var w readyWatchers
	var reads []int
	at := time.Now()
	now := func() time.Time { return at }
	for pr, delay := range []time.Duration{time.Minute, time.Second, time.Minute} {
		number, after := pr+1, delay
		w.add(claimOwner{issue: number}, readypr.Identify("o/r", number), &testReadyMonitor{observe: func(ctx context.Context) readypr.Observation {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("unbounded observation")
			}
			reads = append(reads, number)
			return readypr.Observation{After: after}
		}})
	}
	for i := 0; i < 4; i++ {
		w.poll(context.Background(), discardLogger(), now)
	}
	if !slices.Equal(reads, []int{1, 2, 3}) {
		t.Fatalf("first rotation = %v", reads)
	}
	due, ok := w.deadline()
	if !ok || !due.Equal(at.Add(time.Second)) {
		t.Fatalf("next deadline %v", due)
	}
	at = due
	w.poll(context.Background(), discardLogger(), now)
	if len(reads) != 4 || reads[3] != 2 {
		t.Fatalf("reads = %v", reads)
	}
}

type pauseReportingGate struct {
	*fakeGate
	paused chan struct{}
}

func (g pauseReportingGate) DispatchReady() (bool, <-chan struct{}, time.Time) {
	ready, changed, next := g.fakeGate.DispatchReady()
	if !ready {
		select {
		case g.paused <- struct{}{}:
		default:
		}
	}
	return ready, changed, next
}

func TestQueuedRepairAdmission(t *testing.T) {
	for _, scenario := range []string{"fresh work available", "PR limit reached", "incomplete discovery", "closed while queued"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			gh := &fakeGitHub{issues: []int{1, 2, 3}}
			gate := newFakeGate(true)
			sibling := make(chan struct{})
			release := make(chan struct{})
			fresh := make(chan struct{}, 1)
			queued := make(chan struct{})
			var signal, closed atomic.Bool
			var reads int
			finished := make(chan readypr.Outcome, 1)
			repaired := make(chan int, 1)
			request := readypr.Repair{Head: "current", Conflict: true}
			monitor := &testReadyMonitor{
				observe: func(context.Context) readypr.Observation {
					if closed.Load() {
						return readypr.Observation{Terminal: readypr.Closed}
					}
					o := readypr.Observation{After: time.Millisecond}
					if signal.Load() {
						reads++
						if reads == 3 {
							close(queued)
						}
						o.Repair = request
					}
					return o
				},
				repair: func(_ context.Context, slot int, r readypr.Repair) readypr.Outcome {
					if ready, _, _ := gate.DispatchReady(); !ready || r != request {
						t.Errorf("repair while ready=%t, request %+v", ready, r)
					}
					repaired <- slot
					return readypr.Merged
				},
				finish: func(o readypr.Outcome) { finished <- o },
			}
			p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
				switch issue.Number {
				case 1:
					h := readypr.FromContext(ctx)
					h.PR = readypr.Identify("o/r", 10)
					if !h.Accept(h.PR) {
						t.Error("handoff refused")
						return WorkFailed
					}
					h.Monitor = monitor
					gh.closeIssue(1)
					return WorkTransferred
				case 2:
					close(sibling)
					select {
					case <-release:
					case <-ctx.Done():
					}
					gh.closeIssue(2)
					return WorkMerged
				default:
					fresh <- struct{}{}
					<-ctx.Done()
					return WorkCanceled
				}
			})
			paused := make(chan struct{}, 1)
			p.Gate = pauseReportingGate{gate, paused}
			p.MaxOpenIssuePRs, p.Poll = 2, time.Hour
			done := runPool(ctx, t, p)
			defer func() { cancel(); waitDone(t, done) }()
			waitDone(t, sibling)
			gate.mu.Lock()
			gate.ready = false
			gate.mu.Unlock()
			signal.Store(true)
			waitDone(t, queued)
			gh.mu.Lock()
			switch scenario {
			case "PR limit reached":
				gh.claims = []github.OpenPRClaim{openPR(99, 99)}
			case "incomplete discovery":
				gh.claimErr = errors.New("page unavailable")
			}
			gh.mu.Unlock()
			close(release)
			waitDone(t, paused)
			want := readypr.Merged
			if scenario == "closed while queued" {
				want = readypr.Closed
				closed.Store(true)
			} else {
				gate.resume()
			}
			select {
			case outcome := <-finished:
				if outcome != want {
					t.Fatalf("terminal outcome %s, want %s", outcome, want)
				}
			case <-ctx.Done():
				t.Fatal("queued PR did not finish")
			}
			if want == readypr.Merged {
				select {
				case slot := <-repaired:
					if slot != 1 {
						t.Fatalf("repair in slot %d", slot)
					}
				default:
					t.Fatal("missing repair")
				}
			} else {
				select {
				case <-repaired:
					t.Fatal("repaired a closed PR")
				default:
				}
				gate.resume()
				waitDone(t, fresh)
			}
		})
	}
}

func TestRepairQueueKeepsFIFOAndRechecksEvidence(t *testing.T) {
	ctx := context.Background()
	run := poolRun{claims: newSlotClaims(3)}
	p := Pool{}
	at := time.Now()
	now := func() time.Time { return at }
	var requests [3]readypr.Repair
	dispatched := make(chan readypr.Repair, 3)
	for i := range requests {
		index := i
		pr := readypr.Identify("o/r", i+1)
		owner := run.claims.reserve(i+1, i+1, 2, false, pr)
		monitor := &testReadyMonitor{
			observe: func(context.Context) readypr.Observation {
				return readypr.Observation{After: time.Second, Repair: requests[index]}
			},
			repair: func(_ context.Context, _ int, r readypr.Repair) readypr.Outcome {
				dispatched <- r
				return readypr.Merged
			},
			finish: func(readypr.Outcome) {},
		}
		p.finish(&run, claimCompletion{pr: pr, owner: owner, monitor: monitor}, discardLogger(), now)
	}
	requests[1] = readypr.Repair{Head: "old", Failed: &github.FailedRunAttempt{RunID: 42, Attempt: 1}}
	requests[2] = readypr.Repair{Head: "third", Conflict: true}
	for i := 0; i < 3; i++ {
		run.watchers.poll(ctx, discardLogger(), now)
	}
	requests[0] = readypr.Repair{Head: "first", Conflict: true}
	at = at.Add(time.Second)
	for i := 0; i < 3; i++ {
		run.watchers.poll(ctx, discardLogger(), now)
	}
	if len(run.watchers.queue) != 3 {
		t.Fatalf("queued %d repairs", len(run.watchers.queue))
	}
	requests[1] = readypr.Repair{}
	requests[2] = readypr.Repair{Head: "updated", Failed: &github.FailedRunAttempt{RunID: 73, Attempt: 2}}
	done := make(chan claimCompletion, 1)
	for _, want := range []readypr.Repair{{}, requests[2], requests[0]} {
		admitted := p.admitRepair(ctx, ctx, &run, discardLogger(), now, done)
		if want.Head == "" {
			if admitted {
				t.Fatal("admitted stale CI evidence")
			}
			continue
		}
		if !admitted {
			t.Fatal("repair refused")
		}
		p.finish(&run, <-done, discardLogger(), now)
		if got := <-dispatched; got != want {
			t.Fatalf("admitted %+v, want %+v", got, want)
		}
	}
	if run.report.Succeeded != 2 || len(run.watchers.queue) != 0 || len(run.watchers.rotation) != 1 || !run.claims.excluded()[2] {
		t.Fatal("resolved CI failure did not return to monitoring")
	}
}

func TestRepairAdmissionRechecksProviderAndReturnsOwnership(t *testing.T) {
	ctx := context.Background()
	run := poolRun{claims: newSlotClaims(1)}
	pr := readypr.Identify("o/r", 9)
	owner := run.claims.reserve(7, 1, 2, false, pr)
	gate := newFakeGate(true)
	p := Pool{Gate: gate}
	request := readypr.Repair{Head: "current", Conflict: true}
	observed := 0
	monitor := &testReadyMonitor{
		observe: func(context.Context) readypr.Observation {
			observed++
			if observed == 2 {
				gate.mu.Lock()
				gate.ready = false
				gate.mu.Unlock()
			}
			return readypr.Observation{Repair: request, After: time.Minute}
		},
		repair: func(context.Context, int, readypr.Repair) readypr.Outcome { return "" },
	}
	p.finish(&run, claimCompletion{pr: pr, owner: owner, monitor: monitor}, discardLogger(), time.Now)
	run.watchers.poll(ctx, discardLogger(), time.Now)
	done := make(chan claimCompletion, 1)
	if p.admitRepair(ctx, ctx, &run, discardLogger(), time.Now, done) || len(run.watchers.queue) != 1 || run.claims.free() != 1 {
		t.Fatal("lost queued repair during admission pause")
	}
	gate.resume()
	if !p.admitRepair(ctx, ctx, &run, discardLogger(), time.Now, done) {
		t.Fatal("repair refused after pause")
	}
	event := <-done
	claim := run.claims.issues[7]
	if claim.owner != event.owner || claim.owner.runID != owner.runID || claim.pr != pr || claim.slot != 1 || len(run.watchers.rotation) != 0 {
		t.Fatalf("repair assignment %+v, event %+v", claim, event)
	}
	p.finish(&run, event, discardLogger(), time.Now)
	p.finish(&run, event, discardLogger(), time.Now)
	pending := run.claims.issues[7]
	if pending.owner.generation <= event.owner.generation || pending.owner.runID != owner.runID || pending.slot != 0 || len(run.watchers.rotation) != 1 || len(run.watchers.queue) != 0 {
		t.Fatalf("after repair %+v, watching %d, queued %d", pending, len(run.watchers.rotation), len(run.watchers.queue))
	}
}

func TestQueuedReadFailureRetainsClaimUntilCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := poolRun{claims: newSlotClaims(1)}
	p := Pool{}
	pr := readypr.Identify("o/r", 9)
	owner := run.claims.reserve(7, 1, 2, false, pr)
	at := time.Now()
	now := func() time.Time { return at }
	reads := 0
	var outcome readypr.Outcome
	monitor := &testReadyMonitor{
		observe: func(readCtx context.Context) readypr.Observation {
			reads++
			switch reads {
			case 1:
				return readypr.Observation{Repair: readypr.Repair{Head: "current", Conflict: true}, After: time.Minute}
			case 2:
				return readypr.Observation{Err: errors.New("incomplete PR snapshot"), After: time.Minute}
			default:
				cancel()
				<-readCtx.Done()
				return readypr.Observation{Terminal: readypr.Canceled}
			}
		},
		finish: func(o readypr.Outcome) { outcome = o },
	}
	p.finish(&run, claimCompletion{pr: pr, owner: owner, monitor: monitor}, discardLogger(), now)
	run.watchers.poll(ctx, discardLogger(), now)
	if p.admitRepair(ctx, ctx, &run, discardLogger(), now, nil) || len(run.watchers.queue) != 0 || !run.claims.excluded()[7] {
		t.Fatal("read error lost claim or admitted repair")
	}
	if terminal := run.watchers.poll(ctx, discardLogger(), now); terminal != nil || reads != 2 {
		t.Fatal("polled before retry deadline")
	}
	at = at.Add(time.Minute)
	terminal := run.watchers.poll(ctx, discardLogger(), now)
	if terminal == nil || outcome != readypr.Canceled {
		t.Fatal("canceled read did not retire monitor")
	}
	p.finish(&run, *terminal, discardLogger(), now)
	if !run.claims.drained() {
		t.Fatal("canceled monitor kept its claim")
	}
}

func TestMonitorAdmissionRejectsDuplicatePR(t *testing.T) {
	claims := newSlotClaims(2)
	first := claims.reserve(7, 1, 0, false, readypr.Identity{})
	second := claims.reserve(8, 2, 0, false, readypr.Identity{})
	pr := readypr.Identify("o/r", 9)
	if !claims.acceptReady(first, pr) || claims.acceptReady(second, readypr.Identify("O/R", 9)) {
		t.Fatal("two issues could hand off the same PR")
	}
	pending, ok := claims.transferToPending(first, pr)
	if !ok || claims.acceptReady(pending, pr) || claims.acceptReady(first, pr) || claims.acceptReady(second, pr) {
		t.Fatal("pending PR accepted another transfer")
	}
}

func TestPinnedRepairWaitsWithoutASlot(t *testing.T) {
	for _, wake := range []string{"signal", "deadline"} {
		t.Run(wake, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			gh := &fakeGitHub{issues: []int{1, 2}}
			gate := newFakeGate(true)
			var observed, retryAt atomic.Int64
			var open, quiet atomic.Bool
			repaired, working, release, idle := make(chan int, 1), make(chan struct{}), make(chan struct{}), make(chan struct{}, 8)
			monitor := &testReadyMonitor{
				observe: func(context.Context) readypr.Observation {
					observed.Add(1)
					o := readypr.Observation{After: time.Millisecond, Repair: readypr.Repair{Head: "current", Conflict: true}}
					if quiet.Load() {
						o.After = time.Hour
					}
					return o
				},
				ready: func() (bool, time.Time) {
					at := retryAt.Load()
					if open.Load() || at != 0 && time.Now().UnixNano() >= at {
						return true, time.Time{}
					}
					if at == 0 {
						return false, time.Time{}
					}
					return false, time.Unix(0, at)
				},
				repair: func(_ context.Context, slot int, _ readypr.Repair) readypr.Outcome {
					repaired <- slot
					return readypr.Merged
				},
				finish: func(readypr.Outcome) {},
			}
			p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
				gh.closeIssue(issue.Number)
				if issue.Number == 1 {
					h := readypr.FromContext(ctx)
					h.PR, h.Monitor = readypr.Identify("o/r", 10), monitor
					if !h.Accept(h.PR) {
						t.Error("handoff refused")
					}
					return WorkTransferred
				}
				close(working)
				<-release
				return WorkMerged
			})
			p.Gate, p.MaxOpenIssuePRs, p.Poll = notifyingGate{gate}, 2, time.Hour
			p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				issues, err := gh.fetchIssues(ctx, exclude, limit)
				if len(issues) == 0 {
					idle <- struct{}{}
				}
				return issues, err
			}
			done := runPool(ctx, t, p)
			defer func() { cancel(); waitDone(t, done) }()
			waitDone(t, working)
			for before := observed.Load(); observed.Load() < before+3; time.Sleep(time.Millisecond) {
				if ctx.Err() != nil {
					t.Fatal("the PR of the paused coder is not observed")
				}
			}
			quiet.Store(true)
			if wake == "deadline" {
				retryAt.Store(time.Now().Add(300 * time.Millisecond).UnixNano())
			}
			close(release)
			waitDone(t, idle)
			select {
			case slot := <-repaired:
				if wake != "deadline" {
					t.Fatalf("a paused repair took slot %d", slot)
				}
				return
			case <-time.After(50 * time.Millisecond):
			}
			if wake == "signal" {
				open.Store(true)
				gate.resume()
			}
			select {
			case <-repaired:
			case <-ctx.Done():
				t.Fatal("the repair did not start when its coder became available")
			}
		})
	}
}

func TestPausedRepairDoesNotHideALaterOne(t *testing.T) {
	ctx := context.Background()
	run := poolRun{claims: newSlotClaims(2)}
	run.watchers.claims = run.claims
	early, late := time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)
	var open bool
	repaired := make(chan int, 1)
	for i, ready := range []func() (bool, time.Time){
		func() (bool, time.Time) { return false, late },
		func() (bool, time.Time) { return false, early },
		func() (bool, time.Time) { return open, time.Time{} },
	} {
		pr := readypr.Identify("o/r", i+1)
		owner, _ := run.claims.reservePending(ctx, github.Issue{Number: i + 1}, pr)
		number := i + 1
		run.watchers.queue = append(run.watchers.queue, run.watchers.add(owner, pr, &testReadyMonitor{
			ready: ready,
			observe: func(context.Context) readypr.Observation {
				return readypr.Observation{Repair: readypr.Repair{Head: "h"}}
			},
			repair: func(context.Context, int, readypr.Repair) readypr.Outcome { repaired <- number; return readypr.Merged },
			finish: func(readypr.Outcome) {},
		}))
	}
	if watch, wait := run.watchers.nextRepair(); watch != nil || !wait.waiting || !wait.retryAt.Equal(early) {
		t.Fatalf("next repair = %v, wait %+v; want the earliest known time", watch, wait)
	}
	p, done := Pool{Gate: newFakeGate(true)}, make(chan claimCompletion, 1)
	if p.admitRepair(ctx, ctx, &run, discardLogger(), time.Now, done) || run.claims.active() != 0 {
		t.Fatal("a paused repair was admitted")
	}
	open = true
	if !p.admitRepair(ctx, ctx, &run, discardLogger(), time.Now, done) || <-repaired != 3 {
		t.Fatal("the available repair did not start")
	}
	<-done
	if len(run.watchers.rotation) != 2 || len(run.watchers.queue) != 2 {
		t.Fatalf("watching %d, queued %d; want both paused repairs", len(run.watchers.rotation), len(run.watchers.queue))
	}
}
