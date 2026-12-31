package factory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

type heldPR struct {
	number, issue int
	unreadable    int
	attempts      int
	slot          int
	reads         int
	state         readypr.Observation
	finished      readypr.Outcome
}

type heldSlotsTest struct {
	t      *testing.T
	p      *Pool
	ctx    context.Context
	stop   context.CancelFunc
	logs   *syncBuffer
	mu     sync.Mutex
	prs    []*heldPR
	issues []int
	events []string
	onList func()
	onRead func(*heldPR)

	holdDelay time.Duration
	finished  chan int
}

func newHeldSlotsTest(t *testing.T, slots int, prs ...*heldPR) *heldSlotsTest {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(stop)
	f := &heldSlotsTest{t: t, ctx: ctx, stop: stop, prs: prs, issues: []int{40}, finished: make(chan int)}
	f.p = &Pool{Slots: slots, Poll: time.Millisecond, FetchClaims: f.claims, RecoverReady: f.recover, FetchIssues: f.discover, Work: f.work}
	f.logs, f.p.Logger = capturePool(f.p)
	return f
}

func (f *heldSlotsTest) recordLocked(format string, args ...any) {
	f.events = append(f.events, fmt.Sprintf(format, args...))
}

func (f *heldSlotsTest) claims(context.Context) ([]github.OpenPRClaim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onList != nil {
		f.onList()
	}
	var open []github.OpenPRClaim
	for _, pr := range f.prs {
		if pr.state.Terminal == "" {
			claim := openPR(pr.number, pr.issue)
			claim.Held = pr.state.Hold == readypr.HoldPresent
			open = append(open, claim)
		}
	}
	return open, nil
}

func (f *heldSlotsTest) recover(_ context.Context, listed github.OpenPRClaim) (*readypr.Recovered, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr := f.prs[slices.IndexFunc(f.prs, func(pr *heldPR) bool { return pr.number == listed.Number })]
	pr.attempts++
	if pr.state.Hold == readypr.HoldPresent {
		return nil, readypr.ErrHeld
	}
	if pr.unreadable != 0 {
		pr.unreadable--
		return nil, github.ErrIncomplete
	}
	return &readypr.Recovered{Issue: github.Issue{Number: pr.issue}, Monitor: &testReadyMonitor{
		observe: func(ctx context.Context) readypr.Observation {
			f.mu.Lock()
			defer f.mu.Unlock()
			if ctx.Err() != nil {
				return readypr.Observation{Terminal: readypr.Canceled}
			}
			pr.reads++
			if f.onRead != nil {
				f.onRead(pr)
			}
			o := pr.state
			o.After = time.Millisecond
			if o.Hold == readypr.HoldPresent {
				o.After = max(o.After, f.holdDelay)
			}
			if o.Hold == readypr.HoldUnknown && o.Err == nil {
				o.Hold = readypr.HoldAbsent
			}
			return o
		},
		assign: func(slot int) {
			f.mu.Lock()
			defer f.mu.Unlock()
			pr.slot = slot
			f.recordLocked("#%d in %d", pr.number, slot)
		},
		repair: func(_ context.Context, slot int, _ readypr.Repair) readypr.Outcome {
			f.mu.Lock()
			defer f.mu.Unlock()
			pr.state = readypr.Observation{}
			f.recordLocked("repair #%d in %d", pr.number, slot)
			return ""
		},
		finish: func(outcome readypr.Outcome) {
			f.mu.Lock()
			defer f.mu.Unlock()
			pr.finished = outcome
			f.recordLocked("#%d %s", pr.number, outcome)
		},
	}}, nil
}

func (f *heldSlotsTest) discover(_ context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var found []github.Issue
	for _, n := range f.issues {
		if !exclude[n] && len(found) < limit {
			found = append(found, github.Issue{Number: n})
		}
	}
	return found, nil
}

func (f *heldSlotsTest) work(ctx context.Context, slot int, issue github.Issue, _ func(string)) WorkResult {
	f.mu.Lock()
	f.recordLocked("issue %d in %d", issue.Number, slot)
	f.mu.Unlock()
	<-ctx.Done()
	return WorkCanceled
}

func (f *heldSlotsTest) start() <-chan struct{} {
	f.t.Helper()
	done := runPool(f.ctx, f.t, f.p)
	f.t.Cleanup(func() {
		f.stop()
		waitDone(f.t, done)
	})
	return done
}

func (f *heldSlotsTest) set(number int, state readypr.Observation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, pr := range f.prs {
		if pr.number == number {
			pr.state = state
		}
	}
}

func (f *heldSlotsTest) wait(what string, condition func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		f.mu.Lock()
		met, events := condition(), slices.Clone(f.events)
		f.mu.Unlock()
		if met {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s; events %v\n%s", what, events, logText(f.logs))
		}
	}
}

func (f *heldSlotsTest) waitEvents(want ...string) {
	f.t.Helper()
	f.wait(fmt.Sprintf("events %v", want), func() bool { return len(f.events) >= len(want) })
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.events, want) {
		f.t.Fatalf("events = %v, want %v", f.events, want)
	}
}

func (f *heldSlotsTest) waitReads(number, more int) {
	f.t.Helper()
	f.waitReadsAfter(number, more, func() {})
}

func (f *heldSlotsTest) waitReadsAfter(number, more int, change func()) {
	f.t.Helper()
	pr := f.prs[slices.IndexFunc(f.prs, func(pr *heldPR) bool { return pr.number == number })]
	f.mu.Lock()
	change()
	reads := pr.reads
	f.mu.Unlock()
	f.wait(fmt.Sprintf("%d more reads of #%d", more, number), func() bool { return pr.reads >= reads+more })
}

var (
	mergedPR     = readypr.Observation{Terminal: readypr.Merged}
	conflictedPR = readypr.Observation{Repair: readypr.Repair{Head: "current", Conflict: true}}
	personalPR   = readypr.Observation{Hold: readypr.HoldPresent}
)

func TestRestartReturnsReadyPRToItsSlot(t *testing.T) {
	t.Run("one slot", func(t *testing.T) {
		f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10})
		f.start()
		f.waitReads(20, 5)
		f.waitEvents("#20 in 1")
		f.set(20, mergedPR)
		f.waitEvents("#20 in 1", "#20 merged", "issue 40 in 1")
	})
	t.Run("two slots", func(t *testing.T) {
		f := newHeldSlotsTest(t, 2, &heldPR{number: 20, issue: 10})
		f.issues = []int{40, 41}
		f.start()
		f.waitReads(20, 5)
		f.waitEvents("#20 in 1", "issue 40 in 2")
		f.set(20, mergedPR)
		f.waitEvents("#20 in 1", "issue 40 in 2", "#20 merged", "issue 41 in 1")
	})
}

func TestReadyPRsTakeFreedSlotsBeforeNewIssues(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 22, issue: 12}, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11})
	f.start()
	f.waitReads(22, 3)
	events := []string{"#20 in 1"}
	f.waitEvents(events...)

	f.set(22, conflictedPR)
	f.waitReads(22, 5)
	f.waitEvents(events...)
	f.set(20, mergedPR)
	events = append(events, "#20 merged", "#22 in 1", "repair #22 in 1")
	f.waitEvents(events...)
	f.waitReads(22, 5)
	f.waitReads(21, 5)
	f.waitEvents(events...)

	f.set(22, mergedPR)
	f.set(21, conflictedPR)
	events = append(events, "#22 merged", "#21 in 1", "repair #21 in 1")
	f.waitEvents(events...)
	f.set(21, mergedPR)
	f.waitEvents(append(events, "#21 merged", "issue 40 in 1")...)
}

func TestRepairInAHeldSlotRunsBesideAnotherWorker(t *testing.T) {
	f := newHeldSlotsTest(t, 2, &heldPR{number: 20, issue: 10})
	f.start()
	f.waitEvents("#20 in 1", "issue 40 in 2")
	f.set(20, conflictedPR)
	f.waitEvents("#20 in 1", "issue 40 in 2", "repair #20 in 1")
	f.waitReads(20, 5)
	f.waitEvents("#20 in 1", "issue 40 in 2", "repair #20 in 1")
}

func TestPRForAPersonLeavesItsSlot(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11})
	f.start()
	f.waitEvents("#20 in 1")
	f.set(20, personalPR)
	f.waitEvents("#20 in 1", "#20 in 0", "#21 in 1")
	f.set(20, readypr.Observation{})
	f.waitReads(20, 5)
	f.waitEvents("#20 in 1", "#20 in 0", "#21 in 1")
	f.set(21, mergedPR)
	f.waitEvents("#20 in 1", "#20 in 0", "#21 in 1", "#21 merged", "#20 in 1")
	f.set(20, personalPR)
	f.waitEvents("#20 in 1", "#20 in 0", "#21 in 1", "#21 merged", "#20 in 1", "#20 in 0", "issue 40 in 1")
}

func TestUnsettledPRsWaitForASecondReadBeforeTheySplitSlots(t *testing.T) {
	provisional := readypr.Observation{Provisional: true}
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11, state: provisional})
	reads := 0
	recovered := f.p.RecoverReady
	f.p.RecoverReady = func(ctx context.Context, pr github.OpenPRClaim) (*readypr.Recovered, error) {
		watch, err := recovered(ctx, pr)
		if err == nil && pr.Number == 21 {
			monitor := watch.Monitor.(*testReadyMonitor)
			observe := monitor.observe
			monitor.observe = func(ctx context.Context) readypr.Observation {
				if reads++; reads == 2 {
					f.set(21, conflictedPR)
				}
				return observe(ctx)
			}
		}
		return watch, err
	}
	f.start()
	f.waitEvents("#21 in 1", "repair #21 in 1")
}

func TestUnreadableClaimListBlocksNewIssues(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10})
	listings := 0
	f.p.FetchClaims = func(ctx context.Context) ([]github.OpenPRClaim, error) {
		if listings++; listings <= 3*maxRecoveryReads {
			return nil, errors.New("gh: Bad Gateway (HTTP 502)")
		}
		return f.claims(ctx)
	}
	f.start()
	f.waitReads(20, 2)
	f.waitEvents("#20 in 1")
	if text := logText(f.logs); !strings.Contains(text, "Ready PR recovery incomplete") {
		t.Fatalf("logs = %s", text)
	}
}

func TestUnreadablePRDoesNotStopTheFactory(t *testing.T) {
	for _, limit := range []int{0, 3} {
		t.Run(fmt.Sprintf("limit %d", limit), func(t *testing.T) {
			f := newHeldSlotsTest(t, 2, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11, unreadable: 2 * maxRecoveryReads})
			f.p.MaxOpenIssuePRs = limit
			f.issues = []int{10, 11, 40}
			var attempts int
			discover := f.p.FetchIssues
			f.p.FetchIssues = func(ctx context.Context, exclude map[int]bool, free int) ([]github.Issue, error) {
				f.mu.Lock()
				if attempts == 0 {
					attempts = 2*maxRecoveryReads - f.prs[1].unreadable
				}
				f.mu.Unlock()
				if !exclude[10] || !exclude[11] {
					t.Errorf("selected issues with claims %v", exclude)
				}
				return discover(ctx, exclude, free)
			}
			f.start()
			f.wait("a new issue", func() bool {
				return slices.ContainsFunc(f.events, func(e string) bool { return strings.HasPrefix(e, "issue 40") })
			})
			f.waitReads(21, 2)
			if attempts < maxRecoveryReads || attempts == 2*maxRecoveryReads {
				t.Fatalf("dispatch started after %d reads of the unreadable PR", attempts)
			}
			if text := logText(f.logs); !strings.Contains(text, "dispatch continues without the Ready PRs that cannot be read") {
				t.Fatalf("logs = %s", text)
			}
		})
	}
}

func TestProviderPauseKeepsTheHeldSlot(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10, state: conflictedPR})
	gate := newFakeGate(false)
	f.p.Gate = gate
	f.start()
	f.waitReads(20, 5)
	f.waitEvents("#20 in 1")
	gate.resume()
	f.waitEvents("#20 in 1", "repair #20 in 1")
}

func TestShutdownReleasesHeldSlots(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11})
	done := f.start()
	f.waitEvents("#20 in 1")
	f.stop()
	waitDone(t, done)
	for _, pr := range f.prs {
		if pr.finished != readypr.Canceled {
			t.Fatalf("PR #%d finished with %q", pr.number, pr.finished)
		}
	}
}

func TestOnceDoesNotRecoverReadyPRs(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10})
	f.p.Once = true
	f.p.RecoverReady = func(context.Context, github.OpenPRClaim) (*readypr.Recovered, error) {
		t.Error("--once recovered a Ready PR")
		return nil, nil
	}
	f.p.UpdateArchives = func(context.Context) { t.Error("--once updated archive PRs") }
	f.p.Work = func(context.Context, int, github.Issue, func(string)) WorkResult { return WorkMerged }
	if res := f.p.Run(f.ctx); res.Report == nil || res.Report.Dispatched != 1 {
		t.Fatalf("result = %+v", res)
	}
}

func TestArchivePRsAreUpdatedWhileSlotsAreBusy(t *testing.T) {
	for name, prs := range map[string][]*heldPR{"worker": nil, "waiting PR": {{number: 20, issue: 10, unreadable: 2}}} {
		t.Run(name, func(t *testing.T) {
			f := newHeldSlotsTest(t, 1, prs...)
			updates := 0
			f.p.UpdateArchives = func(context.Context) {
				f.mu.Lock()
				defer f.mu.Unlock()
				if len(prs) != 0 && prs[0].unreadable != 0 {
					t.Error("updated archive PRs before Ready PR recovery")
				}
				updates++
			}
			f.p.OnIdle = func(context.Context) IdleResult {
				t.Error("ran idle work with a busy slot")
				return IdleResult{}
			}
			f.start()
			f.wait("three archive passes", func() bool { return updates >= 3 })
		})
	}
}

func TestSlotsWaitUntilEveryPRIsRead(t *testing.T) {
	t.Run("conflict read on the second pass", func(t *testing.T) {
		f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11, unreadable: 1, state: conflictedPR})
		f.start()
		f.waitEvents("#21 in 1", "repair #21 in 1")
		f.waitReads(20, 3)
		f.waitEvents("#21 in 1", "repair #21 in 1")
	})
	t.Run("never read", func(t *testing.T) {
		f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11, unreadable: -1})
		f.onRead = func(pr *heldPR) {
			if pr.slot != 0 && f.prs[1].attempts < maxRecoveryReads {
				t.Errorf("PR #%d took a slot after %d reads of the unreadable PR", pr.number, f.prs[1].attempts)
			}
		}
		f.start()
		f.waitEvents("#20 in 1")
	})
}

func TestFreedSlotGoesToARepairThatIsStillNeeded(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11}, &heldPR{number: 22, issue: 12})
	f.start()
	f.waitEvents("#20 in 1")
	f.set(21, conflictedPR)
	f.waitReads(21, 2)
	f.set(22, conflictedPR)
	f.waitReads(22, 2)
	f.mu.Lock()
	f.onRead = func(pr *heldPR) {
		if pr.number == 20 && pr.state.Terminal == "" {
			pr.state, f.prs[1].state = mergedPR, readypr.Observation{}
		}
	}
	f.mu.Unlock()
	f.waitEvents("#20 in 1", "#20 merged", "#22 in 1", "repair #22 in 1")
}

func TestTimedOutReadIsRepeatedBeforeASlotIsGiven(t *testing.T) {
	for name, timeouts := range map[string]int{"first read": 1, "every read": -1} {
		t.Run(name, func(t *testing.T) {
			run := poolRun{claims: newSlotClaims(1)}
			run.claims.keepSlots = true
			w := &run.watchers
			w.claims, w.readTimeout = run.claims, 10*time.Millisecond
			var held []int
			reads := 0
			watch := func(number int, observe func(context.Context) readypr.Observation) {
				pr := readypr.Identify("o/r", number)
				w.add(run.claims.reserve(number, 0, 0, false, pr), pr, &testReadyMonitor{
					observe: observe, assign: func(int) { held = append(held, number) },
				})
			}
			watch(20, func(context.Context) readypr.Observation { return readypr.Observation{} })
			watch(21, func(ctx context.Context) readypr.Observation {
				if reads++; timeouts < 0 || reads <= timeouts {
					<-ctx.Done()
					return readypr.Observation{Terminal: readypr.Canceled}
				}
				return conflictedPR
			})
			at := time.Now()
			for i := 0; i < 20 && len(held) == 0; i++ {
				w.poll(context.Background(), discardLogger(), func() time.Time { return at })
				w.fillSlots(context.Background(), false, discardLogger())
				at = at.Add(time.Second)
			}
			want, wantReads := 21, 2
			if timeouts < 0 {
				want, wantReads = 20, maxProvisionalReads
			}
			if !slices.Equal(held, []int{want}) || reads != wantReads {
				t.Fatalf("slots went to %v after %d reads of PR #21, want #%d after %d", held, reads, want, wantReads)
			}
		})
	}
}

func TestHeldPRDoesNotBlockIdleWork(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10})
	f.issues = nil
	entered, release := make(chan struct{}), make(chan struct{})
	passes := 0
	f.p.OnIdle = func(ctx context.Context) IdleResult {
		f.mu.Lock()
		passes++
		first := passes == 1
		if f.prs[0].slot != 0 || !slices.Contains(f.events, "#20 in 0") {
			t.Errorf("idle work ran before PR #20 left its slot: %v", f.events)
		}
		f.mu.Unlock()
		if first {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return IdleResult{}
	}
	f.start()
	f.waitReads(20, 5)
	f.waitEvents("#20 in 1")
	f.set(20, personalPR)
	waitDone(t, entered)
	f.waitReads(20, 3)
	f.set(20, readypr.Observation{})
	f.waitReads(20, 3)
	f.waitEvents("#20 in 1", "#20 in 0")
	close(release)
	f.waitEvents("#20 in 1", "#20 in 0", "#20 in 1")
}

func TestPRReturnedByAPersonIsWatchedAgain(t *testing.T) {
	for _, limit := range []int{0, 3} {
		t.Run(fmt.Sprintf("busy slot, limit %d", limit), func(t *testing.T) {
			f := newHeldSlotsTest(t, 1, &heldPR{number: 21, issue: 11, state: personalPR})
			f.p.MaxOpenIssuePRs = limit
			listings := 0
			f.onList = func() { listings++ }
			f.start()
			f.waitEvents("issue 40 in 1")
			f.wait("more PR lists", func() bool { return listings >= 5 })
			f.mu.Lock()
			attempts := f.prs[0].attempts
			f.mu.Unlock()
			if attempts != 0 {
				t.Fatalf("read the listed held PR %d times", attempts)
			}
			f.set(21, readypr.Observation{})
			f.waitReads(21, 5)
			f.waitEvents("issue 40 in 1")
		})
	}
	t.Run("before a new issue", func(t *testing.T) {
		f := newHeldSlotsTest(t, 1, &heldPR{number: 21, issue: 11, state: personalPR})
		f.issues = nil
		listings := 0
		f.onList = func() {
			if listings++; listings == 5 {
				f.prs[0].state, f.issues = readypr.Observation{}, []int{40}
			}
		}
		f.start()
		f.waitEvents("#21 in 1")
		f.waitReads(21, 5)
		f.waitEvents("#21 in 1")
	})
	t.Run("still held on GitHub", func(t *testing.T) {
		f := newHeldSlotsTest(t, 1, &heldPR{number: 21, issue: 11})
		claims := f.p.FetchClaims
		f.p.FetchClaims = func(ctx context.Context) ([]github.OpenPRClaim, error) {
			prs, err := claims(ctx)
			for i := range prs {
				prs[i].Held = false
			}
			return prs, err
		}
		f.set(21, personalPR)
		f.start()
		f.waitEvents("issue 40 in 1")
		f.set(21, readypr.Observation{})
		f.waitReads(21, 3)
	})
}

func TestWorkerPRForAPersonLeavesItsSlot(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 21, issue: 11, state: personalPR})
	f.issues = []int{40, 41}
	work := f.p.Work
	f.p.Work = func(ctx context.Context, slot int, issue github.Issue, published func(string)) WorkResult {
		if issue.Number != 40 {
			return work(ctx, slot, issue, published)
		}
		f.mu.Lock()
		f.recordLocked("issue 40 in %d", slot)
		f.mu.Unlock()
		handoff := readypr.FromContext(ctx)
		id := readypr.Identify("o/r", 50)
		if handoff.Accept != nil || handoff.Quarantine != nil || !handoff.AcceptHeld(id) {
			t.Error("a held PR cannot leave its slot")
			return WorkFailed
		}
		f.mu.Lock()
		f.prs = append(f.prs, &heldPR{number: 50, issue: 40})
		f.mu.Unlock()
		recovered, err := f.recover(ctx, openPR(50, 40))
		f.set(50, personalPR)
		if err != nil {
			t.Error(err)
			return WorkFailed
		}
		handoff.PR, handoff.Monitor = id, recovered.Monitor
		return WorkTransferred
	}
	f.start()
	events := []string{"issue 40 in 1", "#50 in 0", "issue 41 in 1"}
	f.waitEvents(events...)
	f.waitReads(50, 5)
	f.waitEvents(events...)
	f.set(50, mergedPR)
	f.waitEvents(append(events, "#50 merged")...)
}

func (f *heldSlotsTest) finishWork(issue int) {
	f.t.Helper()
	f.mu.Lock()
	f.issues = slices.DeleteFunc(f.issues, func(n int) bool { return n == issue })
	f.mu.Unlock()
	select {
	case f.finished <- issue:
	case <-f.ctx.Done():
		f.t.Fatalf("no worker finished issue %d", issue)
	}
}

func finishingWork(f *heldSlotsTest) WorkFunc {
	return func(ctx context.Context, slot int, issue github.Issue, _ func(string)) WorkResult {
		f.mu.Lock()
		f.recordLocked("issue %d in %d", issue.Number, slot)
		f.mu.Unlock()
		select {
		case <-f.finished:
			return WorkMerged
		case <-ctx.Done():
			return WorkCanceled
		}
	}
}

func TestPRReturnedBetweenReadsPrecedesANewIssue(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10})
	f.issues, f.holdDelay = nil, time.Hour
	f.p.Work = finishingWork(f)
	f.start()
	events := []string{"#20 in 1"}
	f.waitEvents(events...)
	for _, issue := range []int{40, 41} {
		f.mu.Lock()
		f.issues = []int{issue, issue + 1}
		f.mu.Unlock()
		f.set(20, personalPR)
		events = append(events, "#20 in 0", fmt.Sprintf("issue %d in 1", issue))
		f.waitEvents(events...)
		f.set(20, conflictedPR)
		f.finishWork(issue)
		events = append(events, "#20 in 1", "repair #20 in 1")
		f.waitEvents(events...)
	}
}

func TestCleanReturnedPRDoesNotTakeTheSlotOfAnUnreadReturnedPR(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10}, &heldPR{number: 21, issue: 11})
	f.issues, f.holdDelay = nil, time.Hour
	f.p.Work = finishingWork(f)
	f.start()
	f.waitEvents("#20 in 1")
	f.set(20, personalPR)
	f.waitEvents("#20 in 1", "#20 in 0", "#21 in 1")
	f.mu.Lock()
	f.issues = []int{40, 41}
	f.mu.Unlock()
	f.set(21, personalPR)
	events := []string{"#20 in 1", "#20 in 0", "#21 in 1", "#21 in 0", "issue 40 in 1"}
	f.waitEvents(events...)

	f.mu.Lock()
	f.prs[0].state, f.prs[1].state = readypr.Observation{}, conflictedPR
	var order []int
	f.onRead = func(pr *heldPR) { order = append(order, pr.number) }
	f.mu.Unlock()
	f.finishWork(40)
	events = append(events, "#21 in 1", "repair #21 in 1")
	f.waitEvents(events...)
	f.mu.Lock()
	if len(order) == 0 || order[0] != 20 {
		t.Errorf("read the returned PRs in order %v, want the clean PR first", order)
	}
	f.mu.Unlock()
	f.set(21, mergedPR)
	f.waitEvents(append(events, "#21 merged", "#20 in 1")...)
}

type returnedPRs struct {
	*readyWatchers
	taken []int
	at    time.Time
}

func newReturnedPRs(slots int, states ...readypr.Observation) *returnedPRs {
	claims := newSlotClaims(slots)
	claims.keepSlots = true
	w := &returnedPRs{readyWatchers: &readyWatchers{claims: claims}, at: time.Now()}
	var listed []github.OpenPRClaim
	for i := range states {
		number, state := 20+i, states[i]
		pr := readypr.Identify("o/r", number)
		watch := w.add(claims.reserve(number, 0, 0, false, pr), pr, &testReadyMonitor{
			observe: func(context.Context) readypr.Observation { return state },
			assign:  func(int) { w.taken = append(w.taken, number) },
		})
		w.setHeld(watch, true, discardLogger())
		listed = append(listed, openPR(number, number))
	}
	w.recheckReturned(listed)
	return w
}

func (w *returnedPRs) read(count int) {
	for i := 0; i < count; i++ {
		w.poll(context.Background(), discardLogger(), func() time.Time { return w.at })
	}
}

func (w *returnedPRs) fill() []int {
	w.fillSlots(context.Background(), false, discardLogger())
	return w.taken
}

func TestSlotsForReturnedPRs(t *testing.T) {
	clean := readypr.Observation{Hold: readypr.HoldAbsent, After: time.Hour}
	conflicted := conflictedPR
	conflicted.Hold, conflicted.After = readypr.HoldAbsent, time.Hour
	held := personalPR
	unreadable := readypr.Observation{Err: errors.New("gh: Bad Gateway (HTTP 502)"), Provisional: true}

	t.Run("enough slots", func(t *testing.T) {
		w := newReturnedPRs(2, clean, unreadable)
		w.read(1)
		if got := w.fill(); !slices.Equal(got, []int{20}) {
			t.Fatalf("slots went to %v while one slot per PR was free, want #20", got)
		}
	})
	t.Run("confirmed repair", func(t *testing.T) {
		w := newReturnedPRs(1, conflicted, unreadable)
		w.read(1)
		if got := w.fill(); !slices.Equal(got, []int{20}) {
			t.Fatalf("slots went to %v, want the confirmed repair #20", got)
		}
	})
	for name, state := range map[string]readypr.Observation{"still held": held, "unreadable": unreadable} {
		t.Run(name, func(t *testing.T) {
			w := newReturnedPRs(1, clean, state)
			w.read(1)
			for reads := 0; reads < maxProvisionalReads; reads++ {
				if got := w.fill(); len(got) != 0 {
					t.Fatalf("slot went to %v after %d reads of #21", got, reads)
				}
				w.read(1)
			}
			if got := w.fill(); !slices.Equal(got, []int{20}) {
				t.Fatalf("slots went to %v after %d reads of #21, want #20", got, maxProvisionalReads)
			}
		})
	}
	t.Run("another slot is released", func(t *testing.T) {
		w := newReturnedPRs(2, clean, clean, conflicted)
		worker := w.claims.reserve(9, 1, 0, false, readypr.Identity{})
		w.read(2)
		if got := w.fill(); len(got) != 0 {
			t.Fatalf("slots went to %v before #22 was read", got)
		}
		w.claims.retire(worker, false)
		w.recheckPending()
		if got := w.fill(); len(got) != 0 {
			t.Fatalf("slots went to %v before #22 was read", got)
		}
		w.read(3)
		if got := w.fill(); !slices.Equal(got, []int{22, 20}) {
			t.Fatalf("slots went to %v, want the repair #22 and then #20", got)
		}
	})
}

func TestHoldThatOnlyTheReadShowsDelaysNewIssuesBriefly(t *testing.T) {
	unreadable := readypr.Observation{Err: errors.New("gh: Bad Gateway (HTTP 502)"), Provisional: true}
	for name, state := range map[string]readypr.Observation{"held": personalPR, "unreadable": unreadable} {
		t.Run(name, func(t *testing.T) {
			f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10})
			f.issues = nil
			f.p.Work = finishingWork(f)
			claims, discover := f.p.FetchClaims, f.p.FetchIssues
			listings, listed, discovered, returning, cleared := 0, 0, 0, false, false
			f.onList = func() {
				listings++
				if returning {
					returning, cleared = false, true
					f.prs[0].state, f.issues, listed = state, []int{40, 41, 42}, f.prs[0].reads
				}
			}
			f.p.FetchClaims = func(ctx context.Context) ([]github.OpenPRClaim, error) {
				prs, err := claims(ctx)
				f.mu.Lock()
				defer f.mu.Unlock()
				for i := range prs {
					prs[i].Held = prs[i].Held && !cleared
				}
				return prs, err
			}
			f.p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				f.mu.Lock()
				if listed != 0 && discovered == 0 {
					discovered = f.prs[0].reads
				}
				f.mu.Unlock()
				return discover(ctx, exclude, limit)
			}
			f.start()
			f.waitEvents("#20 in 1")
			f.set(20, personalPR)
			f.waitEvents("#20 in 1", "#20 in 0")
			f.mu.Lock()
			returning = true
			f.mu.Unlock()
			events := []string{"#20 in 1", "#20 in 0", "issue 40 in 1"}
			f.waitEvents(events...)
			f.mu.Lock()
			if reads := discovered - listed; reads < maxProvisionalReads || reads > 2*maxProvisionalReads {
				t.Errorf("issue 40 waited for %d reads of the PR", reads)
			}
			listings = 0
			f.mu.Unlock()
			f.waitReads(20, 5)

			f.finishWork(40)
			events = append(events, "issue 41 in 1")
			f.waitEvents(events...)
			f.mu.Lock()
			if listings > 3 {
				t.Errorf("listed open PRs %d times for one free slot", listings)
			}
			f.mu.Unlock()
			f.waitReadsAfter(20, 1, func() { f.prs[0].state, f.holdDelay = personalPR, time.Hour })
			f.set(20, conflictedPR)
			f.finishWork(41)
			f.waitEvents(append(events, "#20 in 1", "repair #20 in 1")...)
		})
	}
}

func TestHoldThatOnlyTheListShowsDoesNotKeepAPRFromItsSlot(t *testing.T) {
	f := newHeldSlotsTest(t, 1, &heldPR{number: 20, issue: 10})
	claims, held := f.p.FetchClaims, false
	f.p.FetchClaims = func(ctx context.Context) ([]github.OpenPRClaim, error) {
		prs, err := claims(ctx)
		for i := range prs {
			prs[i].Held = held
		}
		held = true
		return prs, err
	}
	f.issues = nil
	f.start()
	f.waitEvents("#20 in 1")
	f.set(20, personalPR)
	f.waitEvents("#20 in 1", "#20 in 0")
	f.set(20, readypr.Observation{})
	f.waitEvents("#20 in 1", "#20 in 0", "#20 in 1")
	f.waitReads(20, 5)
	f.waitEvents("#20 in 1", "#20 in 0", "#20 in 1")
}

func TestReturnedPRThatCannotBeReadHoldsBackNewIssuesWithoutALimit(t *testing.T) {
	for _, limit := range []int{0, 3} {
		t.Run(fmt.Sprintf("limit %d", limit), func(t *testing.T) {
			f := newHeldSlotsTest(t, 1, &heldPR{number: 21, issue: 11, state: personalPR})
			f.p.MaxOpenIssuePRs, f.issues = limit, nil
			listings, started := 0, 0
			f.onList = func() {
				listings++
				recoveryPass := listings%2 == 1
				f.p.Poll = time.Millisecond
				if limit != 0 && recoveryPass && listings <= 5 {
					f.p.Poll = time.Hour
				}
				if listings == 5 {
					f.prs[0].state, f.prs[0].unreadable, f.issues = readypr.Observation{}, 4, []int{40}
				}
			}
			discover := f.p.FetchIssues
			f.p.FetchIssues = func(ctx context.Context, exclude map[int]bool, free int) ([]github.Issue, error) {
				issues, err := discover(ctx, exclude, free)
				f.mu.Lock()
				defer f.mu.Unlock()
				if len(issues) != 0 {
					started = f.prs[0].attempts
				}
				return issues, err
			}
			f.p.Work = func(ctx context.Context, _ int, _ github.Issue, _ func(string)) WorkResult {
				f.mu.Lock()
				f.recordLocked("issue")
				f.mu.Unlock()
				<-ctx.Done()
				return WorkCanceled
			}
			f.start()
			f.waitReads(21, 3)
			if limit == 0 {
				f.waitEvents("#21 in 1")
				return
			}
			f.waitEvents("issue")
			f.mu.Lock()
			defer f.mu.Unlock()
			if started != 2 {
				t.Fatalf("the issue waited for %d reads of the PR, want 2", started)
			}
		})
	}
}
