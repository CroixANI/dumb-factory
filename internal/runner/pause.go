package runner

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"dumb-factory/internal/config"
)

// Backoff bounds for quota pauses whose reset time is unknown.
const (
	// PauseInitialBackoff is the first retry delay after a quota failure
	// without a credible reset time.
	PauseInitialBackoff = 5 * time.Minute
	// PauseMaxBackoff caps the exponential retry delay.
	PauseMaxBackoff = time.Hour
)

// Pause event kinds emitted by PauseCoordinator.
const (
	// PauseEventPaused reports that a provider entered a pause.
	PauseEventPaused = "paused"
	// PauseEventExtended reports that a later quota failure moved the next
	// attempt of an existing pause.
	PauseEventExtended = "deadline_extended"
	// PauseEventProbe reports that one waiting call was admitted to test
	// recovery after the deadline.
	PauseEventProbe = "probe"
	// PauseEventRecovered reports that a recovery probe succeeded and the
	// pause was lifted.
	PauseEventRecovered = "recovered"
)

// PauseEvent is a sanitized pause transition. It never carries harness
// output, prompts or transcript paths.
type PauseEvent struct {
	// Kind is one of the PauseEvent* constants.
	Kind string
	// Time is the UTC observation time.
	Time time.Time
	// Provider is the canonical provider name.
	Provider string
	// Role is the role of the call that caused the transition.
	Role string
	// Reason is the quota reason category, e.g. QuotaReasonUsageLimit.
	Reason string
	// NextAttempt is the UTC time of the next admitted attempt. It is zero
	// for probe and recovery events.
	NextAttempt time.Time
	// ResetAt is the UTC provider-reported reset time, zero when unknown.
	ResetAt time.Time
}

// PauseObserver receives pause transitions, for example to forward them to
// the telemetry writer. It is called outside the coordinator lock, once per
// transition, and must not block: scheduling never depends on it.
type PauseObserver func(PauseEvent)

// Clock abstracts time for the coordinator so tests can use a fake clock.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// NewTimer returns a timer that fires once after d.
	NewTimer(d time.Duration) Timer
}

// Timer is a cancellable one-shot timer.
type Timer interface {
	// C returns the channel that receives the fire time.
	C() <-chan time.Time
	// Stop prevents the timer from firing.
	Stop() bool
}

// SystemClock is the real-time Clock.
type SystemClock struct{}

// Now returns time.Now().
func (SystemClock) Now() time.Time { return time.Now() }

// NewTimer wraps time.NewTimer.
func (SystemClock) NewTimer(d time.Duration) Timer { return sysTimer{time.NewTimer(d)} }

type sysTimer struct{ t *time.Timer }

func (s sysTimer) C() <-chan time.Time { return s.t.C }
func (s sysTimer) Stop() bool          { return s.t.Stop() }

// PauseOptions configures a PauseCoordinator. Zero values select defaults.
type PauseOptions struct {
	// Clock defaults to SystemClock.
	Clock Clock
	// Logger receives one structured log line per transition. Defaults to
	// slog.Default().
	Logger *slog.Logger
	// Observer optionally receives the same transitions.
	Observer PauseObserver
	// InitialBackoff defaults to PauseInitialBackoff.
	InitialBackoff time.Duration
	// MaxBackoff defaults to PauseMaxBackoff.
	MaxBackoff time.Duration
}

// PauseStatus is a point-in-time view of one provider's pause.
type PauseStatus struct {
	// Paused reports whether new calls are suspended.
	Paused bool
	// NextAttempt is when a recovery probe may start.
	NextAttempt time.Time
	// ResetAt is the provider-reported reset time, zero when unknown.
	ResetAt time.Time
	// Probing reports whether a recovery probe is in flight.
	Probing bool
}

// providerPause is the coordinator state of one provider.
type providerPause struct {
	paused   bool
	deadline time.Time
	resetAt  time.Time
	reason   string
	backoff  time.Duration // last unknown-reset delay; 0 when unused
	probe    uint64        // token of the in-flight recovery probe; 0 when none
	gen      uint64        // incremented on every pause, extension and recovery
}

// PauseCoordinator shares quota pauses across all slots and roles of the
// process, keyed by canonical provider. Calls obtain a Permit with Acquire
// before invoking a harness and report the outcome with Permit.Done.
//
// While a provider is paused, Acquire blocks until the deadline; at expiry
// exactly one waiter is admitted as a recovery probe. A quota failure
// extends the pause to the later deadline; a successful probe lifts it.
// Outcomes of calls admitted under an older generation never lift a newer
// pause. The lock is never held while waiting, running subprocesses or
// notifying observers.
type PauseCoordinator struct {
	clock    Clock
	logger   *slog.Logger
	observer PauseObserver
	initial  time.Duration
	max      time.Duration

	mu        sync.Mutex
	providers map[string]*providerPause
	changed   chan struct{} // closed and replaced on every state change
	tokens    uint64        // last issued probe token
}

// NewPauseCoordinator returns a coordinator with no paused providers.
func NewPauseCoordinator(opts PauseOptions) *PauseCoordinator {
	c := &PauseCoordinator{
		clock:     opts.Clock,
		logger:    opts.Logger,
		observer:  opts.Observer,
		initial:   opts.InitialBackoff,
		max:       opts.MaxBackoff,
		providers: map[string]*providerPause{},
		changed:   make(chan struct{}),
	}
	if c.clock == nil {
		c.clock = SystemClock{}
	}
	if c.logger == nil {
		c.logger = slog.Default()
	}
	if c.initial <= 0 {
		c.initial = PauseInitialBackoff
	}
	if c.max <= 0 {
		c.max = PauseMaxBackoff
	}
	if c.max < c.initial {
		c.max = c.initial
	}
	return c
}

// canonicalPauseProvider maps aliases ("agy") to the canonical provider.
func canonicalPauseProvider(p string) string {
	return config.AgentConfig{Provider: p}.ResolvedCoder().Provider
}

// state returns the provider state, creating it. c.mu must be held.
func (c *PauseCoordinator) state(provider string) *providerPause {
	st := c.providers[provider]
	if st == nil {
		st = &providerPause{}
		c.providers[provider] = st
	}
	return st
}

// broadcast wakes every waiter. c.mu must be held.
func (c *PauseCoordinator) broadcast() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// Changes returns a channel closed on the next state change of any
// provider. Schedulers select on it together with the next deadline from
// Status, so a missed change only delays them until that deadline.
func (c *PauseCoordinator) Changes() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.changed
}

// Status reports the pause state of provider.
func (c *PauseCoordinator) Status(provider string) PauseStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.providers[canonicalPauseProvider(provider)]
	if st == nil || !st.paused {
		return PauseStatus{}
	}
	return PauseStatus{Paused: true, NextAttempt: st.deadline, ResetAt: st.resetAt, Probing: st.probe != 0}
}

// Available reports whether a call to provider could be admitted now,
// either because it is not paused or because a recovery probe is due.
func (c *PauseCoordinator) Available(provider string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.providers[canonicalPauseProvider(provider)]
	return st == nil || !st.paused || (st.probe == 0 && !c.clock.Now().Before(st.deadline))
}

// Permit admits one harness call. Exactly one of Done or Release must be
// called; later calls are no-ops.
type Permit struct {
	c        *PauseCoordinator
	provider string
	role     string
	gen      uint64
	token    uint64 // probe token; 0 for ordinary calls
	once     sync.Once
}

// Probe reports whether the permit is the recovery probe of a pause.
func (p *Permit) Probe() bool { return p.token != 0 }

// Provider returns the canonical provider of the permit.
func (p *Permit) Provider() string { return p.provider }

// Acquire blocks until a call to provider may start or ctx is done. It
// returns ctx.Err() on cancellation without reserving anything.
func (c *PauseCoordinator) Acquire(ctx context.Context, provider, role string) (*Permit, error) {
	provider = canonicalPauseProvider(provider)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p, changed, wait := c.tryAcquire(provider, role)
		if p != nil {
			return p, nil
		}

		var timerC <-chan time.Time
		var timer Timer
		if wait > 0 {
			timer = c.clock.NewTimer(wait)
			timerC = timer.C()
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-timerC:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// TryAcquire admits a call to provider only if that is possible right now:
// the provider is not paused, or a recovery probe is due and unreserved (the
// returned permit is then that probe). It never blocks; ok is false when the
// call must not start. Checking and reserving happen under one lock, so a
// concurrent pause or probe cannot slip in between.
func (c *PauseCoordinator) TryAcquire(provider, role string) (p *Permit, ok bool) {
	p, _, _ = c.tryAcquire(canonicalPauseProvider(provider), role)
	return p, p != nil
}

// tryAcquire admits a call if possible. Otherwise it returns the change
// channel to wait on and the delay until the deadline (zero while a probe is
// in flight). provider must be canonical.
func (c *PauseCoordinator) tryAcquire(provider, role string) (*Permit, <-chan struct{}, time.Duration) {
	c.mu.Lock()
	st := c.state(provider)
	now := c.clock.Now()
	if !st.paused {
		gen := st.gen
		c.mu.Unlock()
		return &Permit{c: c, provider: provider, role: role, gen: gen}, nil, 0
	}
	if st.probe == 0 && !now.Before(st.deadline) {
		c.tokens++
		st.probe = c.tokens
		ev := PauseEvent{Kind: PauseEventProbe, Time: now.UTC(), Provider: provider, Role: role, Reason: st.reason, ResetAt: utcOrZero(st.resetAt)}
		p := &Permit{c: c, provider: provider, role: role, gen: st.gen, token: st.probe}
		c.broadcast()
		c.mu.Unlock()
		c.emit(ev)
		return p, nil, 0
	}
	changed := c.changed
	var wait time.Duration
	if st.probe == 0 {
		wait = st.deadline.Sub(now)
	}
	c.mu.Unlock()
	return nil, changed, wait
}

// Release returns the permit without an outcome, for example when the call
// was canceled or never reached the harness. A released probe frees its
// reservation so another waiter can probe; the pause stays in place.
func (p *Permit) Release() {
	p.once.Do(func() { p.c.release(p) })
}

// Done reports the outcome of the admitted call. A QuotaError pauses or
// extends the pause of the permit's provider. A nil error from the current
// recovery probe lifts the pause; from any other call it changes nothing.
// Cancellation (context.Canceled) and other errors only release a probe
// reservation, following the caller's ordinary error path.
func (p *Permit) Done(err error) {
	p.once.Do(func() {
		if qe, ok := AsQuotaError(err); ok {
			p.c.quota(p, qe)
			return
		}
		if err == nil {
			p.c.success(p)
			return
		}
		p.c.release(p)
	})
}

// release frees a probe reservation without changing the pause.
func (c *PauseCoordinator) release(p *Permit) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.endProbe(p) {
		c.broadcast()
	}
}

// endProbe clears the reservation held by p and reports whether it did.
// The reservation is tracked by token, not generation, so a probe whose
// pause was extended meanwhile still frees it. c.mu must be held.
func (c *PauseCoordinator) endProbe(p *Permit) bool {
	st := c.state(p.provider)
	if p.token == 0 || st.probe != p.token {
		return false
	}
	st.probe = 0
	return true
}

// success lifts the pause when p is the current generation's probe.
func (c *PauseCoordinator) success(p *Permit) {
	c.mu.Lock()
	st := c.state(p.provider)
	ended := c.endProbe(p)
	if !ended || !st.paused || st.gen != p.gen {
		// Ordinary calls and stale probes never lift a pause.
		if ended {
			c.broadcast()
		}
		c.mu.Unlock()
		return
	}
	now := c.clock.Now()
	ev := PauseEvent{Kind: PauseEventRecovered, Time: now.UTC(), Provider: p.provider, Role: p.role, Reason: st.reason}
	*st = providerPause{gen: st.gen + 1}
	c.broadcast()
	c.mu.Unlock()
	c.emit(ev)
}

// quota records a verified quota failure observed by p.
func (c *PauseCoordinator) quota(p *Permit, qe *QuotaError) {
	c.mu.Lock()
	st := c.state(p.provider)
	now := c.clock.Now()
	// The caller's role (implementation, review, fix, archive) is more
	// specific than the harness role recorded in the QuotaError.
	role := p.role
	if role == "" {
		role = qe.Role
	}
	reason := qe.Reason
	if reason == "" {
		reason = QuotaReasonUsageLimit
	}
	ended := c.endProbe(p)
	currentProbe := ended && st.paused && st.gen == p.gen
	knownReset := qe.ResetKnown() && qe.ResetAt.After(now)

	kind := ""
	switch {
	case st.paused && !currentProbe && !knownReset:
		// A concurrent or stale failure without a credible reset time adds no
		// information to an active pause: the current deadline, backoff and
		// generation stay, so a live probe's outcome is still honored.
	case knownReset:
		switch {
		case !st.paused:
			kind = PauseEventPaused
		case currentProbe || qe.ResetAt.After(st.deadline):
			kind = PauseEventExtended
		}
		if kind != "" {
			st.deadline = qe.ResetAt
			st.resetAt = qe.ResetAt
		}
	default:
		// Unknown reset that starts a pause or fails the current probe. Double
		// the delay only when a due probe failed again.
		kind = PauseEventPaused
		if st.paused {
			kind = PauseEventExtended
		}
		if st.backoff == 0 || !currentProbe {
			st.backoff = c.initial
		} else {
			st.backoff = min(2*st.backoff, c.max)
		}
		st.deadline = now.Add(st.backoff)
		st.resetAt = time.Time{}
	}
	if kind == "" {
		// An earlier, equal or unknown deadline from a concurrent failure
		// changes nothing; the later valid deadline already applies.
		if ended {
			c.broadcast()
		}
		c.mu.Unlock()
		return
	}
	st.paused = true
	st.reason = reason
	st.gen++
	ev := PauseEvent{Kind: kind, Time: now.UTC(), Provider: p.provider, Role: role, Reason: reason, NextAttempt: st.deadline.UTC(), ResetAt: utcOrZero(st.resetAt)}
	c.broadcast()
	c.mu.Unlock()
	c.emit(ev)
}

// emit logs and forwards one transition. It must be called without c.mu.
func (c *PauseCoordinator) emit(ev PauseEvent) {
	attrs := []any{
		"event", ev.Kind,
		"provider", ev.Provider,
		"role", ev.Role,
		"reason", ev.Reason,
		"observed_at", ev.Time.Format(time.RFC3339),
	}
	if !ev.NextAttempt.IsZero() {
		attrs = append(attrs, "next_attempt", ev.NextAttempt.Format(time.RFC3339))
	}
	if !ev.ResetAt.IsZero() {
		attrs = append(attrs, "reset_at", ev.ResetAt.Format(time.RFC3339))
	}
	c.logger.Info("harness quota pause", attrs...)
	if c.observer != nil {
		c.observer(ev)
	}
}

// utcOrZero converts t to UTC, keeping the zero value.
func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC()
}
