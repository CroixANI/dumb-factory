package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

type resumePoolTest struct {
	p    *Pool
	root string
	ctx  context.Context
	stop context.CancelFunc
}

func newResumePoolTest(t *testing.T, slots int) *resumePoolTest {
	t.Helper()
	root := t.TempDir()
	owner, err := store.AcquireRepoLock(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 12*time.Second)
	t.Cleanup(func() {
		stop()
		_ = owner.Release()
	})
	return &resumePoolTest{
		root: root, ctx: ctx, stop: stop,
		p: &Pool{
			Slots: slots, Poll: time.Hour, Logger: quietLogger(),
			Resume:      &ResumeOptions{Owner: owner, Watched: func(store.ResumeRequest) bool { return false }},
			FetchClaims: func(context.Context) (map[int]string, error) { return nil, nil },
			FetchIssues: func(context.Context, map[int]bool, int) ([]github.Issue, error) { return nil, nil },
		},
	}
}

func (f *resumePoolTest) start(t *testing.T) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.p.Run(f.ctx)
	}()
	t.Cleanup(func() {
		f.stop()
		waitDone(t, done)
	})
	return done
}

func (f *resumePoolTest) submit(t *testing.T, pr int) *store.ResumeTicket {
	t.Helper()
	ticket, err := store.SubmitResume(f.ctx, f.root, "o", "r", pr, strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func wantResumeReply(ctx context.Context, t *testing.T, ticket *store.ResumeTicket, want store.ResumeDisposition) {
	t.Helper()
	got, err := ticket.Wait(ctx)
	if err != nil || got != want {
		t.Fatalf("PR %d disposition = %q, %v, want %q", ticket.Request().PR, got, err, want)
	}
}

func testResumeWork(issue int, run func(context.Context, int, bool) WorkResult) ResumeWork {
	return ResumeWork{Issue: issue, ReopenCount: 2, Reserve: func() bool { return true }, Release: func() {}, Run: run}
}

func TestResumeDuringDiscoveryWinsSlotAndIssueAgainstStaleResults(t *testing.T) {
	t.Parallel()
	f := newResumePoolTest(t, 2)
	discovering, releaseDiscovery := make(chan struct{}), make(chan struct{})
	started, ordinary := make(chan int, 2), make(chan int, 2)
	f.p.FetchIssues = func(ctx context.Context, _ map[int]bool, _ int) ([]github.Issue, error) {
		close(discovering)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-releaseDiscovery:
			return []github.Issue{{Number: 97}, {Number: 98}}, nil
		}
	}
	f.p.Work = func(ctx context.Context, _ int, issue github.Issue) WorkResult {
		ordinary <- issue.Number
		<-ctx.Done()
		return WorkCanceled
	}
	f.p.Resume.Prepare = func(context.Context, store.ResumeRequest) (ResumeWork, error) {
		return testResumeWork(97, func(ctx context.Context, slot int, _ bool) WorkResult {
			started <- slot
			<-ctx.Done()
			return WorkCanceled
		}), nil
	}
	done := f.start(t)
	waitDone(t, discovering)
	first, duplicate := f.submit(t, 116), f.submit(t, 116)
	a, err := first.Wait(f.ctx)
	b, secondErr := duplicate.Wait(f.ctx)
	firstWon := a == store.ResumeAccepted && b == store.ResumeBusy
	secondWon := a == store.ResumeBusy && b == store.ResumeAccepted
	if err != nil || secondErr != nil || (!firstWon && !secondWon) {
		t.Fatalf("duplicate replies = %q, %q (%v, %v)", a, b, err, secondErr)
	}
	select {
	case slot := <-started:
		if slot != 1 {
			t.Fatalf("resume slot = %d, want slot 1", slot)
		}
	case <-f.ctx.Done():
		t.Fatal("resume did not start while discovery was blocked")
	}
	close(releaseDiscovery)
	select {
	case issue := <-ordinary:
		if issue != 98 {
			t.Fatalf("stale discovery started issue %d", issue)
		}
	case <-f.ctx.Done():
		t.Fatal("unrelated ordinary issue did not start")
	}
	wantResumeReply(f.ctx, t, f.submit(t, 222), store.ResumeBusy)
	f.stop()
	waitDone(t, done)
	if len(started) != 0 || len(ordinary) != 0 {
		t.Fatal("more than one resume or ordinary worker ran")
	}
}

func TestResumeLosesIssueToDiscoveryDuringPreflight(t *testing.T) {
	t.Parallel()
	f := newResumePoolTest(t, 2)
	discovering, discover := make(chan struct{}), make(chan struct{})
	reading, resolve := make(chan struct{}), make(chan struct{})
	ordinary := make(chan struct{})
	var runs atomic.Int32
	f.p.FetchIssues = func(ctx context.Context, _ map[int]bool, _ int) ([]github.Issue, error) {
		select {
		case <-discovering:
			return nil, nil
		default:
			close(discovering)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-discover:
			return []github.Issue{{Number: 97}}, nil
		}
	}
	f.p.Work = func(ctx context.Context, _ int, _ github.Issue) WorkResult {
		close(ordinary)
		<-ctx.Done()
		return WorkCanceled
	}
	f.p.Resume.Prepare = func(ctx context.Context, _ store.ResumeRequest) (ResumeWork, error) {
		close(reading)
		select {
		case <-ctx.Done():
			return ResumeWork{}, ctx.Err()
		case <-resolve:
			return testResumeWork(97, func(context.Context, int, bool) WorkResult {
				runs.Add(1)
				return WorkFailed
			}), nil
		}
	}
	f.start(t)
	waitDone(t, discovering)
	request := f.submit(t, 116)
	waitDone(t, reading)
	close(discover)
	waitDone(t, ordinary)
	close(resolve)
	wantResumeReply(f.ctx, t, request, store.ResumeBusy)
	if runs.Load() != 0 {
		t.Fatal("resume duplicated the issue already claimed by discovery")
	}
}

type pausedResumeGate struct {
	started chan struct{}
	once    sync.Once
}

func (g *pausedResumeGate) DispatchReady() (bool, <-chan struct{}, time.Time) {
	g.once.Do(func() { close(g.started) })
	return false, nil, time.Time{}
}

func (*pausedResumeGate) ExhaustedProviders() []string { return nil }

func TestResumeBusyWhileIdleOrPausedOrWatched(t *testing.T) {
	for _, kind := range []string{"idle", "paused", "watched", "became-watched"} {
		kind := kind
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := newResumePoolTest(t, 2)
			started := make(chan struct{})
			var preflights atomic.Int32
			f.p.Resume.Prepare = func(context.Context, store.ResumeRequest) (ResumeWork, error) {
				preflights.Add(1)
				if kind == "became-watched" {
					return ResumeWork{Issue: 97, Reserve: func() bool { return false }, Release: func() {}, Run: func(context.Context, int, bool) WorkResult {
						t.Error("ran despite losing the PR claim")
						return WorkFailed
					}}, nil
				}
				return ResumeWork{}, errors.New("unexpected read")
			}
			if kind == "idle" {
				f.p.OnIdle = func(ctx context.Context) IdleResult {
					close(started)
					<-ctx.Done()
					return IdleResult{}
				}
			} else {
				f.p.FetchClaims = func(context.Context) (map[int]string, error) {
					close(started)
					return nil, nil
				}
				if kind == "watched" {
					f.p.Resume.Watched = func(store.ResumeRequest) bool { return true }
				}
				if kind == "paused" {
					f.p.Gate = &pausedResumeGate{started: started}
				}
			}
			f.start(t)
			waitDone(t, started)
			wantResumeReply(f.ctx, t, f.submit(t, 116), store.ResumeBusy)
			wantReads := int32(0)
			if kind == "became-watched" {
				wantReads = 1
			}
			if got := preflights.Load(); got != wantReads {
				t.Fatalf("preflights = %d, want %d", got, wantReads)
			}
		})
	}
}

func TestResumeLostReplyRunsOnceAndShutdownDrains(t *testing.T) {
	t.Parallel()
	f := newResumePoolTest(t, 1)
	discovered := make(chan struct{})
	f.p.FetchClaims = func(context.Context) (map[int]string, error) {
		select {
		case <-discovered:
		default:
			close(discovered)
		}
		return nil, nil
	}
	started := make(chan bool, 2)
	stopping, cleanup := make(chan struct{}), make(chan struct{})
	f.p.Resume.Prepare = func(context.Context, store.ResumeRequest) (ResumeWork, error) {
		return testResumeWork(97, func(ctx context.Context, _ int, replyLost bool) WorkResult {
			started <- replyLost
			<-ctx.Done()
			close(stopping)
			select {
			case <-cleanup:
			case <-time.After(5 * time.Second):
				t.Error("test never let the worker finish")
			}
			return WorkCanceled
		}), nil
	}
	done := f.start(t)
	waitDone(t, discovered)
	ticket := f.submit(t, 116)
	dir := filepath.Join(filepath.Dir(f.p.Resume.Owner.Path()), "resume-mailbox")
	if err := os.Mkdir(filepath.Join(dir, "reply-"+ticket.Request().ID+".json"), store.DirPerm); err != nil {
		t.Fatal(err)
	}
	select {
	case lost := <-started:
		if !lost {
			t.Fatal("worker did not see the acknowledgement failure")
		}
	case <-f.ctx.Done():
		t.Fatal("lost reply prevented the accepted worker from running")
	}
	wantResumeReply(f.ctx, t, f.submit(t, 116), store.ResumeBusy)
	f.stop()
	waitDone(t, stopping)
	select {
	case <-done:
		t.Fatal("pool returned before the worker released resources")
	default:
	}
	if _, err := store.AcquireRepoLock(f.root, "o", "r"); !errors.Is(err, store.ErrRepoLocked) {
		t.Fatalf("repository lock while draining = %v", err)
	}
	close(cleanup)
	waitDone(t, done)
	if _, err := os.Stat(filepath.Join(dir, "owner.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owner advertisement after shutdown = %v", err)
	}
	if len(started) != 0 {
		t.Fatal("lost reply caused replay")
	}
}

func TestResumeShutdownDuringPreflightNeverReserves(t *testing.T) {
	t.Parallel()
	f := newResumePoolTest(t, 1)
	discovered, reading, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	f.p.FetchClaims = func(context.Context) (map[int]string, error) {
		close(discovered)
		return nil, nil
	}
	f.p.Resume.Prepare = func(ctx context.Context, _ store.ResumeRequest) (ResumeWork, error) {
		close(reading)
		<-ctx.Done()
		select {
		case <-release:
		case <-time.After(5 * time.Second):
			t.Error("test never finished the preflight")
		}
		work := testResumeWork(97, func(context.Context, int, bool) WorkResult {
			t.Error("canceled preflight started a worker")
			return WorkFailed
		})
		work.Reserve = func() bool {
			t.Error("canceled preflight reserved the PR")
			return false
		}
		return work, nil
	}
	done := f.start(t)
	waitDone(t, discovered)
	f.submit(t, 116)
	waitDone(t, reading)
	f.stop()
	select {
	case <-done:
		t.Fatal("pool returned before preflight drained")
	default:
	}
	close(release)
	waitDone(t, done)
}

func TestOnceDoesNotAdvertiseOrConsumeResume(t *testing.T) {
	t.Parallel()
	f := newResumePoolTest(t, 1)
	f.p.Once = true
	f.p.Resume.Prepare = func(context.Context, store.ResumeRequest) (ResumeWork, error) {
		t.Error("single batch admitted a resume")
		return ResumeWork{}, nil
	}
	f.p.FetchClaims = func(ctx context.Context) (map[int]string, error) {
		_, err := store.SubmitResume(ctx, f.root, "o", "r", 116, strings.Repeat("a", 40))
		if !errors.Is(err, store.ErrResumeUnavailable) {
			t.Errorf("single-batch mailbox = %v", err)
		}
		return nil, nil
	}
	outcome := f.p.Run(f.ctx)
	if outcome.Report == nil || outcome.Failed {
		t.Fatalf("single batch = %+v", outcome)
	}
}

func TestResumeCancellationAtPRReservationRollsBack(t *testing.T) {
	f := newResumePoolTest(t, 1)
	mailbox, err := f.p.Resume.Owner.StartResumeMailbox()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mailbox.Close() }()
	f.submit(t, 116)
	admissions, err := mailbox.Scan(f.ctx)
	if err != nil || len(admissions) != 1 {
		t.Fatalf("scan = %v, %v", admissions, err)
	}
	slots := &slotClaims{issues: make(map[int]int), busy: make([]bool, 2)}
	released := false
	work := ResumeWork{
		Issue: 97,
		Reserve: func() bool {
			f.stop()
			return true
		},
		Release: func() { released = true },
		Run: func(context.Context, int, bool) WorkResult {
			t.Error("ran a canceled reservation")
			return WorkFailed
		},
	}
	f.p.resolveResume(f.ctx, f.p.Logger, slots, make(chan workerDone, 1), resumePreflight{admission: admissions[0], work: work}, false)
	if !released || slots.count() != 0 {
		t.Fatalf("reservation survived cancellation, PR released = %v, occupied slots = %d", released, slots.count())
	}
}

func TestResumeReleasesSlotAndNeverReplaysRequestAfterLostReply(t *testing.T) {
	t.Parallel()
	f := newResumePoolTest(t, 1)
	discovered := make(chan struct{})
	merged := make(chan struct{})
	f.p.Merged = make(map[int]int)
	f.p.FetchClaims = func(context.Context) (map[int]string, error) {
		select {
		case <-discovered:
		default:
			close(discovered)
		}
		if f.p.Merged[97] == 2 {
			select {
			case <-merged:
			default:
				close(merged)
			}
		}
		return nil, nil
	}
	started := make(chan string, 3)
	f.p.Resume.Prepare = func(_ context.Context, req store.ResumeRequest) (ResumeWork, error) {
		return testResumeWork(97, func(context.Context, int, bool) WorkResult {
			started <- req.ID
			return WorkMerged
		}), nil
	}
	f.start(t)
	waitDone(t, discovered)
	first := f.submit(t, 116)
	dir := filepath.Join(filepath.Dir(f.p.Resume.Owner.Path()), "resume-mailbox")
	if err := os.Mkdir(filepath.Join(dir, "reply-"+first.Request().ID+".json"), store.DirPerm); err != nil {
		t.Fatal(err)
	}
	waitDone(t, merged)
	second := f.submit(t, 116)
	wantResumeReply(f.ctx, t, second, store.ResumeAccepted)
	for _, want := range []string{first.Request().ID, second.Request().ID} {
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("worker for %s, want %s", got, want)
			}
		case <-f.ctx.Done():
			t.Fatal("worker never ran")
		}
	}
}

// delayedResumeContext lets the parent report cancellation immediately while
// callbacks used to cancel child contexts remain blocked.
type delayedResumeContext struct {
	context.Context
	propagate <-chan struct{}
}

func (c delayedResumeContext) Value(any) any { return nil }

func (c delayedResumeContext) AfterFunc(cancel func()) func() bool {
	return context.AfterFunc(c.Context, func() {
		<-c.propagate
		cancel()
	})
}

func TestResumeParentCancellationRejectsLateReservationAndDrainsAcceptedWorker(t *testing.T) {
	t.Parallel()
	f := newResumePoolTest(t, 2)
	trackChildren, discover, checkWatched, cleanup := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	propagate := sync.OnceFunc(func() { close(trackChildren) })
	finishDiscovery := sync.OnceFunc(func() { close(discover) })
	finishWatched := sync.OnceFunc(func() { close(checkWatched) })
	finishCleanup := sync.OnceFunc(func() { close(cleanup) })
	f.ctx = delayedResumeContext{Context: f.ctx, propagate: trackChildren}

	discovering, checkingLate, workerStopping, workerReleased := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	f.p.FetchClaims = func(context.Context) (map[int]string, error) {
		close(discovering)
		<-discover
		return nil, nil
	}
	lateChecks := 0 // only used by the mailbox goroutine
	f.p.Resume.Watched = func(req store.ResumeRequest) bool {
		if req.PR == 117 {
			lateChecks++
			if lateChecks == 2 { // Inside Resolve, before reserving the PR.
				close(checkingLate)
				<-checkWatched
			}
		}
		return false
	}
	var lateReservations atomic.Int32
	f.p.Resume.Prepare = func(_ context.Context, req store.ResumeRequest) (ResumeWork, error) {
		if req.PR == 117 {
			work := testResumeWork(98, func(context.Context, int, bool) WorkResult { return WorkFailed })
			work.Reserve = func() bool {
				lateReservations.Add(1)
				return true
			}
			return work, nil
		}
		work := testResumeWork(97, func(ctx context.Context, _ int, _ bool) WorkResult {
			<-ctx.Done()
			close(workerStopping)
			<-cleanup
			return WorkCanceled
		})
		work.Release = func() { close(workerReleased) }
		return work, nil
	}

	done := f.start(t)
	t.Cleanup(func() {
		finishWatched()
		finishDiscovery()
		propagate()
		finishCleanup()
	})
	waitDone(t, discovering)
	wantResumeReply(f.ctx, t, f.submit(t, 116), store.ResumeAccepted)
	late := f.submit(t, 117)
	waitDone(t, checkingLate)

	// Leave discovery blocked so it cannot drive shutdown. The mailbox must
	// observe parent cancellation at the reservation boundary on its own.
	f.stop()
	finishWatched()
	replyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wantResumeReply(replyCtx, t, late, store.ResumeRefused)
	if got := lateReservations.Load(); got != 0 {
		t.Fatalf("mailbox tried to reserve %d PRs after parent cancellation", got)
	}
	waitDone(t, workerStopping)

	finishDiscovery()
	// Observe the mailbox withdrawal while the accepted worker still holds
	// its PR. The pool must continue draining after admission has stopped.
	ownerFile := filepath.Join(filepath.Dir(f.p.Resume.Owner.Path()), "resume-mailbox", "owner.json")
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, err := os.Stat(ownerFile)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
			t.Fatal("pool returned before withdrawing admission and draining the worker")
		case <-replyCtx.Done():
			t.Fatal("mailbox remained advertised during shutdown")
		case <-ticker.C:
		}
	}
	select {
	case <-done:
		t.Fatal("pool returned while the accepted worker still held its PR")
	default:
	}
	finishCleanup()
	waitDone(t, done)
	select {
	case <-workerReleased:
	default:
		t.Fatal("pool returned before the accepted worker released its PR")
	}
}
