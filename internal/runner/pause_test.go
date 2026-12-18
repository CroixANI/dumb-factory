package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// fakeClock is a manually advanced Clock.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	clock *fakeClock
	at    time.Time
	ch    chan time.Time
	done  bool
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{now: t} }

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) NewTimer(d time.Duration) Timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := &fakeTimer{clock: f, at: f.now.Add(d), ch: make(chan time.Time, 1)}
	f.timers = append(f.timers, t)
	return t
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := !t.done
	t.done = true
	return was
}

// Advance moves the clock and fires due timers.
func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
	for _, t := range f.timers {
		if !t.done && !t.at.After(f.now) {
			t.done = true
			t.ch <- f.now
		}
	}
}

// pending returns the number of armed timers.
func (f *fakeClock) pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, t := range f.timers {
		if !t.done {
			n++
		}
	}
	return n
}

// armedAt returns the number of armed timers due at t.
func (f *fakeClock) armedAt(t time.Time) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, tm := range f.timers {
		if !tm.done && tm.at.Equal(t) {
			n++
		}
	}
	return n
}

// eventually polls cond until it holds or the test times out.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

type eventRecorder struct {
	mu     sync.Mutex
	events []PauseEvent
}

func (r *eventRecorder) observe(ev PauseEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *eventRecorder) kinds() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.events))
	for i, ev := range r.events {
		out[i] = ev.Kind
	}
	return out
}

func (r *eventRecorder) last() PauseEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.events[len(r.events)-1]
}

var pauseStart = time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)

func newTestCoordinator(t *testing.T) (*PauseCoordinator, *fakeClock, *eventRecorder) {
	t.Helper()
	clk := newFakeClock(pauseStart)
	rec := &eventRecorder{}
	c := NewPauseCoordinator(PauseOptions{
		Clock:    clk,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Observer: rec.observe,
	})
	return c, clk, rec
}

func quotaErr(reset time.Time) error {
	return &QuotaError{Provider: ProviderClaude, Role: "coder", Reason: QuotaReasonUsageLimit, ResetAt: reset}
}

func mustAcquire(t *testing.T, c *PauseCoordinator, provider, role string) *Permit {
	t.Helper()
	p, err := c.Acquire(context.Background(), provider, role)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	return p
}

// pause puts provider into a pause with an unknown reset.
func pause(t *testing.T, c *PauseCoordinator, reset time.Time) {
	t.Helper()
	mustAcquire(t, c, ProviderClaude, "coder").Done(quotaErr(reset))
}

type acquired struct {
	p   *Permit
	err error
}

func startWaiters(ctx context.Context, c *PauseCoordinator, n int) chan acquired {
	out := make(chan acquired, n)
	for i := 0; i < n; i++ {
		go func() {
			p, err := c.Acquire(ctx, ProviderClaude, "reviewer")
			out <- acquired{p, err}
		}()
	}
	return out
}

func noResult(t *testing.T, ch chan acquired) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("unexpected admission: probe=%v err=%v", r.p != nil && r.p.Probe(), r.err)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestPauseConcurrentWaitersSingleProbe(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	pause(t, c, time.Time{})
	st := c.Status(ProviderClaude)
	if !st.Paused || !st.NextAttempt.Equal(pauseStart.Add(PauseInitialBackoff)) {
		t.Fatalf("status = %+v", st)
	}

	const n = 5
	results := startWaiters(context.Background(), c, n)
	eventually(t, "waiters armed", func() bool { return clk.pending() == n })
	noResult(t, results)

	clk.Advance(PauseInitialBackoff)
	probe := <-results
	if probe.err != nil || !probe.p.Probe() {
		t.Fatalf("first admission = %+v", probe)
	}
	noResult(t, results)
	if !c.Status(ProviderClaude).Probing {
		t.Fatal("status does not report the probe")
	}

	probe.p.Done(nil)
	for i := 0; i < n-1; i++ {
		r := <-results
		if r.err != nil || r.p.Probe() {
			t.Fatalf("waiter after recovery = %+v", r)
		}
		r.p.Done(nil)
	}
	if c.Status(ProviderClaude).Paused {
		t.Fatal("still paused after recovery")
	}
	want := []string{PauseEventPaused, PauseEventProbe, PauseEventRecovered}
	if got := rec.kinds(); !equalStrings(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestPauseConcurrentFailuresSingleTransition(t *testing.T) {
	c, _, rec := newTestCoordinator(t)
	a := mustAcquire(t, c, ProviderClaude, "coder")
	b := mustAcquire(t, c, ProviderClaude, "reviewer")
	var wg sync.WaitGroup
	for _, p := range []*Permit{a, b} {
		wg.Add(1)
		go func(p *Permit) {
			defer wg.Done()
			p.Done(quotaErr(time.Time{}))
		}(p)
	}
	wg.Wait()
	if got := rec.kinds(); !equalStrings(got, []string{PauseEventPaused}) {
		t.Fatalf("events = %v, want one pause", got)
	}
	if got := c.Status(ProviderClaude).NextAttempt; !got.Equal(pauseStart.Add(PauseInitialBackoff)) {
		t.Fatalf("next attempt = %v", got)
	}
}

func TestPauseDeadlineExtension(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	early := pauseStart.Add(time.Hour)
	late := pauseStart.Add(3 * time.Hour)
	a := mustAcquire(t, c, ProviderClaude, "coder")
	b := mustAcquire(t, c, ProviderClaude, "reviewer")
	d := mustAcquire(t, c, ProviderClaude, "fix")

	a.Done(quotaErr(early))

	// A waiter blocked on the early deadline wakes on the extension and
	// re-arms on the later deadline.
	results := startWaiters(context.Background(), c, 1)
	eventually(t, "waiter armed on early deadline", func() bool { return clk.armedAt(early) == 1 })

	b.Done(quotaErr(late))
	d.Done(quotaErr(early)) // earlier deadline never shortens the pause
	eventually(t, "waiter re-armed on late deadline", func() bool {
		return clk.armedAt(early) == 0 && clk.armedAt(late) == 1
	})

	st := c.Status(ProviderClaude)
	if !st.NextAttempt.Equal(late) || !st.ResetAt.Equal(late) {
		t.Fatalf("status = %+v, want later deadline %v", st, late)
	}
	if got := rec.kinds(); !equalStrings(got, []string{PauseEventPaused, PauseEventExtended}) {
		t.Fatalf("events = %v", got)
	}
	ev := rec.last()
	if ev.Role != "reviewer" || ev.Provider != ProviderClaude || ev.Reason != QuotaReasonUsageLimit ||
		!ev.NextAttempt.Equal(late) || ev.NextAttempt.Location() != time.UTC || ev.Time.Location() != time.UTC {
		t.Fatalf("extension event = %+v", ev)
	}

	// The waiter respects the later deadline.
	clk.Advance(time.Hour)
	noResult(t, results)
	clk.Advance(2 * time.Hour)
	if r := <-results; r.err != nil || !r.p.Probe() {
		t.Fatalf("admission = %+v", r)
	}
}

func TestPauseConcurrentUnknownResetKeepsDeadline(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	a := mustAcquire(t, c, ProviderClaude, "coder")
	b := mustAcquire(t, c, ProviderClaude, "reviewer")
	a.Done(quotaErr(time.Time{}))
	clk.Advance(time.Second)
	b.Done(quotaErr(time.Time{}))

	if got := rec.kinds(); !equalStrings(got, []string{PauseEventPaused}) {
		t.Fatalf("events = %v, want one pause", got)
	}
	if got := c.Status(ProviderClaude).NextAttempt; !got.Equal(pauseStart.Add(PauseInitialBackoff)) {
		t.Fatalf("next attempt = %v, want unchanged", got)
	}
}

func TestPauseUnknownResetKeepsShorterKnownReset(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	reset := pauseStart.Add(time.Minute)
	a := mustAcquire(t, c, ProviderClaude, "coder")
	b := mustAcquire(t, c, ProviderClaude, "reviewer")
	a.Done(quotaErr(reset))
	clk.Advance(time.Second)
	b.Done(quotaErr(time.Time{}))

	st := c.Status(ProviderClaude)
	if !st.NextAttempt.Equal(reset) || !st.ResetAt.Equal(reset) {
		t.Fatalf("status = %+v, want known reset %v", st, reset)
	}
	if got := rec.kinds(); !equalStrings(got, []string{PauseEventPaused}) {
		t.Fatalf("events = %v, want one pause", got)
	}

	// The first probe failing without a reset starts the initial backoff.
	clk.Advance(time.Minute)
	mustAcquire(t, c, ProviderClaude, "coder").Done(quotaErr(time.Time{}))
	if got := c.Status(ProviderClaude).NextAttempt.Sub(clk.Now()); got != PauseInitialBackoff {
		t.Fatalf("backoff after known reset = %v", got)
	}
}

func TestPauseStaleUnknownResetDuringProbe(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	old := mustAcquire(t, c, ProviderClaude, "fix")
	pause(t, c, time.Time{})
	clk.Advance(PauseInitialBackoff)
	probe := mustAcquire(t, c, ProviderClaude, "reviewer")
	if !probe.Probe() {
		t.Fatal("expected probe")
	}
	clk.Advance(time.Second)
	old.Done(quotaErr(time.Time{}))
	if st := c.Status(ProviderClaude); !st.Probing || !st.NextAttempt.Equal(pauseStart.Add(PauseInitialBackoff)) {
		t.Fatalf("status after stale failure = %+v", st)
	}

	probe.Done(nil)
	if c.Status(ProviderClaude).Paused {
		t.Fatal("live probe success rejected after stale failure")
	}
	want := []string{PauseEventPaused, PauseEventProbe, PauseEventRecovered}
	if got := rec.kinds(); !equalStrings(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestPauseKnownResetProbeFailsUnknown(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	reset := pauseStart.Add(time.Hour)
	pause(t, c, reset)
	clk.Advance(time.Hour)
	p := mustAcquire(t, c, ProviderClaude, "coder")
	if !p.Probe() {
		t.Fatal("expected probe")
	}
	if ev := rec.last(); !ev.ResetAt.Equal(reset) {
		t.Fatalf("probe event = %+v", ev)
	}
	p.Done(quotaErr(time.Time{}))

	st := c.Status(ProviderClaude)
	if !st.ResetAt.IsZero() || !st.NextAttempt.Equal(clk.Now().Add(PauseInitialBackoff)) {
		t.Fatalf("status = %+v, want unknown reset", st)
	}
	if ev := rec.last(); ev.Kind != PauseEventExtended || !ev.ResetAt.IsZero() {
		t.Fatalf("extension event = %+v", ev)
	}
	clk.Advance(PauseInitialBackoff)
	mustAcquire(t, c, ProviderClaude, "coder").Release()
	if ev := rec.last(); ev.Kind != PauseEventProbe || !ev.ResetAt.IsZero() {
		t.Fatalf("next probe event = %+v", ev)
	}
}

func TestPauseProbeFailureCappedBackoff(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	pause(t, c, time.Time{})
	want := []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour}
	delay := PauseInitialBackoff
	for i, next := range want {
		clk.Advance(delay)
		p := mustAcquire(t, c, ProviderClaude, "coder")
		if !p.Probe() {
			t.Fatalf("attempt %d: not a probe", i)
		}
		p.Done(quotaErr(time.Time{}))
		st := c.Status(ProviderClaude)
		if got := st.NextAttempt.Sub(clk.Now()); got != next || st.Probing {
			t.Fatalf("attempt %d: delay = %v probing=%v, want %v", i, got, st.Probing, next)
		}
		delay = next
	}
	if got := len(rec.kinds()); got != 1+2*len(want) {
		t.Fatalf("events = %v", rec.kinds())
	}

	// Recovery resets the backoff for the next pause.
	clk.Advance(delay)
	mustAcquire(t, c, ProviderClaude, "coder").Done(nil)
	pause(t, c, time.Time{})
	if got := c.Status(ProviderClaude).NextAttempt.Sub(clk.Now()); got != PauseInitialBackoff {
		t.Fatalf("backoff after recovery = %v", got)
	}
}

func TestPauseProbeFailureWithKnownReset(t *testing.T) {
	c, clk, _ := newTestCoordinator(t)
	pause(t, c, time.Time{})
	clk.Advance(PauseInitialBackoff)
	reset := clk.Now().Add(2 * time.Hour)
	mustAcquire(t, c, ProviderClaude, "coder").Done(quotaErr(reset))
	if st := c.Status(ProviderClaude); !st.NextAttempt.Equal(reset) || !st.ResetAt.Equal(reset) {
		t.Fatalf("status = %+v", st)
	}
}

func TestPauseStaleResults(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	old := mustAcquire(t, c, ProviderClaude, "coder")
	older := mustAcquire(t, c, ProviderClaude, "fix")
	pause(t, c, time.Time{})

	// A call admitted before the pause cannot lift it.
	old.Done(nil)
	if !c.Status(ProviderClaude).Paused {
		t.Fatal("stale success lifted the pause")
	}

	// A probe whose pause is extended meanwhile cannot lift the newer pause,
	// but still frees its reservation.
	clk.Advance(PauseInitialBackoff)
	probe := mustAcquire(t, c, ProviderClaude, "reviewer")
	if !probe.Probe() {
		t.Fatal("expected probe")
	}
	newer := clk.Now().Add(time.Hour)
	older.Done(quotaErr(newer))
	probe.Done(nil)
	st := c.Status(ProviderClaude)
	if !st.Paused || st.Probing || !st.NextAttempt.Equal(newer) {
		t.Fatalf("status = %+v", st)
	}
	want := []string{PauseEventPaused, PauseEventProbe, PauseEventExtended}
	if got := rec.kinds(); !equalStrings(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestPauseCancellation(t *testing.T) {
	c, clk, _ := newTestCoordinator(t)
	pause(t, c, time.Time{})

	ctx, cancel := context.WithCancel(context.Background())
	results := startWaiters(ctx, c, 2)
	eventually(t, "waiters armed", func() bool { return clk.pending() == 2 })
	cancel()
	for i := 0; i < 2; i++ {
		if r := <-results; !errors.Is(r.err, context.Canceled) || r.p != nil {
			t.Fatalf("canceled waiter = %+v", r)
		}
	}
	if st := c.Status(ProviderClaude); st.Probing {
		t.Fatal("canceled waiter reserved a probe")
	}
	if _, err := c.Acquire(ctx, ProviderClaude, "coder"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire on canceled ctx = %v", err)
	}
}

func TestPauseCanceledProbeReleasesReservation(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(*Permit)
	}{
		{"release", (*Permit).Release},
		{"canceled", func(p *Permit) { p.Done(context.Canceled) }},
		{"ordinary error", func(p *Permit) { p.Done(errors.New("exit status 1")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, rec := newTestCoordinator(t)
			pause(t, c, time.Time{})
			clk.Advance(PauseInitialBackoff)
			probe := mustAcquire(t, c, ProviderClaude, "coder")
			results := startWaiters(context.Background(), c, 1)
			noResult(t, results)

			tc.end(probe)
			r := <-results
			if r.err != nil || !r.p.Probe() {
				t.Fatalf("next waiter = %+v, want a probe", r)
			}
			if !c.Status(ProviderClaude).Paused {
				t.Fatal("pause lifted without a successful probe")
			}
			want := []string{PauseEventPaused, PauseEventProbe, PauseEventProbe}
			if got := rec.kinds(); !equalStrings(got, want) {
				t.Fatalf("events = %v, want %v", got, want)
			}
		})
	}
}

func TestPauseProvidersIndependentAndAliased(t *testing.T) {
	c, _, _ := newTestCoordinator(t)
	mustAcquire(t, c, "agy", "coder").Done(&QuotaError{Provider: ProviderAntigravity, Role: "coder", Reason: QuotaReasonUsageLimit})
	if !c.Status(ProviderAntigravity).Paused || c.Available(" AGY ") {
		t.Fatal("alias not shared with canonical provider")
	}
	if c.Status(ProviderClaude).Paused || !c.Available(ProviderCodex) {
		t.Fatal("other providers paused")
	}
	p := mustAcquire(t, c, ProviderClaude, "coder")
	if p.Probe() || p.Provider() != ProviderClaude {
		t.Fatalf("permit = %+v", p)
	}
}

func TestPauseObserverOutsideLock(t *testing.T) {
	clk := newFakeClock(pauseStart)
	var c *PauseCoordinator
	var seen []PauseStatus
	c = NewPauseCoordinator(PauseOptions{
		Clock:  clk,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Observer: func(ev PauseEvent) {
			// Re-entering the coordinator would deadlock if the lock were held.
			seen = append(seen, c.Status(ev.Provider))
		},
	})
	pause(t, c, pauseStart.Add(time.Hour))
	if len(seen) != 1 || !seen[0].Paused {
		t.Fatalf("observer saw %+v", seen)
	}
}

func TestPauseChangesAndAvailability(t *testing.T) {
	c, clk, _ := newTestCoordinator(t)
	if !c.Available(ProviderClaude) {
		t.Fatal("fresh provider unavailable")
	}
	ch := c.Changes()
	pause(t, c, time.Time{})
	select {
	case <-ch:
	default:
		t.Fatal("pause did not signal a change")
	}
	if c.Available(ProviderClaude) {
		t.Fatal("paused provider available before deadline")
	}
	clk.Advance(PauseInitialBackoff)
	if !c.Available(ProviderClaude) {
		t.Fatal("probe not available at deadline")
	}
	p := mustAcquire(t, c, ProviderClaude, "coder")
	if c.Available(ProviderClaude) {
		t.Fatal("available while a probe is in flight")
	}
	p.Done(nil)
	p.Done(quotaErr(time.Time{})) // second outcome is ignored
	if c.Status(ProviderClaude).Paused {
		t.Fatal("repeated Done changed state")
	}
}

// TestPauseTryAcquireNeverBlocks checks that TryAcquire admits ordinary calls
// and the single due probe, and refuses without blocking or arming timers
// during a pause or while a probe is in flight.
func TestPauseTryAcquireNeverBlocks(t *testing.T) {
	c, clk, rec := newTestCoordinator(t)
	p, ok := c.TryAcquire("agy", "review")
	if !ok || p.Probe() || p.Provider() != ProviderAntigravity {
		t.Fatalf("unpaused TryAcquire = %+v, %v", p, ok)
	}
	p.Release()

	pause(t, c, time.Time{})
	if p, ok := c.TryAcquire(ProviderClaude, "fix"); ok || p != nil {
		t.Fatalf("TryAcquire admitted a paused provider: %+v", p)
	}
	if n := clk.pending(); n != 0 {
		t.Fatalf("TryAcquire armed %d timers", n)
	}

	clk.Advance(PauseInitialBackoff)
	probe, ok := c.TryAcquire(ProviderClaude, "fix")
	if !ok || !probe.Probe() {
		t.Fatalf("due TryAcquire = %+v, %v; want the probe", probe, ok)
	}
	if got := rec.last(); got.Kind != PauseEventProbe || got.Role != "fix" {
		t.Fatalf("event = %+v", got)
	}
	if _, ok := c.TryAcquire(ProviderClaude, "review"); ok {
		t.Fatal("second caller admitted while the probe is in flight")
	}
	probe.Done(nil)
	if _, ok := c.TryAcquire(ProviderClaude, "review"); !ok {
		t.Fatal("not admitted after recovery")
	}
}

func TestPauseBackoffOptionsClamp(t *testing.T) {
	c := NewPauseCoordinator(PauseOptions{InitialBackoff: 2 * time.Hour, MaxBackoff: time.Minute, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if c.initial != 2*time.Hour || c.max != 2*time.Hour {
		t.Fatalf("initial=%v max=%v", c.initial, c.max)
	}
}

func TestPauseEventRoleAndReasonDefaults(t *testing.T) {
	c, _, rec := newTestCoordinator(t)
	mustAcquire(t, c, ProviderClaude, "archive").Done(&QuotaError{Provider: ProviderClaude, Role: "coder"})
	ev := rec.last()
	if ev.Role != "archive" || ev.Reason != QuotaReasonUsageLimit || !ev.ResetAt.IsZero() {
		t.Fatalf("event = %+v", ev)
	}

	c, _, rec = newTestCoordinator(t)
	mustAcquire(t, c, ProviderClaude, "").Done(&QuotaError{Provider: ProviderClaude, Role: "reviewer"})
	if ev := rec.last(); ev.Role != "reviewer" {
		t.Fatalf("event = %+v", ev)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
