package runner

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/shutdown"
)

const (
	PauseInitialBackoff = 5 * time.Minute
	PauseMaxBackoff     = time.Hour
)

const (
	PauseEventPaused    = "paused"
	PauseEventExtended  = "deadline_extended"
	PauseEventProbe     = "probe"
	PauseEventRecovered = "recovered"
)

type PauseEvent struct {
	Kind        string
	Time        time.Time
	Provider    string
	Role        string
	Reason      string
	NextAttempt time.Time
	ResetAt     time.Time
}

type PauseObserver func(PauseEvent)

type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

type SystemClock struct{}

func (SystemClock) Now() time.Time { return time.Now() }

func (SystemClock) NewTimer(d time.Duration) Timer { return sysTimer{time.NewTimer(d)} }

type sysTimer struct{ t *time.Timer }

func (s sysTimer) C() <-chan time.Time { return s.t.C }
func (s sysTimer) Stop() bool          { return s.t.Stop() }

type PauseOptions struct {
	Clock          Clock
	Logger         *slog.Logger
	Observer       PauseObserver
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

type PauseStatus struct {
	Paused      bool
	NextAttempt time.Time
	ResetAt     time.Time
	Probing     bool
}

type providerPause struct {
	paused   bool
	deadline time.Time
	resetAt  time.Time
	reason   string
	backoff  time.Duration
	probe    uint64
	gen      uint64
}

type PauseCoordinator struct {
	clock    Clock
	logger   *slog.Logger
	observer PauseObserver
	initial  time.Duration
	max      time.Duration

	mu        sync.Mutex
	providers map[string]*providerPause
	changed   chan struct{}
	tokens    uint64
}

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

func canonicalPauseProvider(p string) string {
	return config.AgentConfig{Provider: p}.ResolvedCoder().Provider
}

func (c *PauseCoordinator) state(provider string) *providerPause {
	st := c.providers[provider]
	if st == nil {
		st = &providerPause{}
		c.providers[provider] = st
	}
	return st
}

func (c *PauseCoordinator) broadcast() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *PauseCoordinator) Wake() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.broadcast()
}

func (c *PauseCoordinator) Changes() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.changed
}

func (c *PauseCoordinator) Status(provider string) PauseStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.providers[canonicalPauseProvider(provider)]
	if st == nil || !st.paused {
		return PauseStatus{}
	}
	return PauseStatus{Paused: true, NextAttempt: st.deadline, ResetAt: st.resetAt, Probing: st.probe != 0}
}

func (c *PauseCoordinator) Available(provider string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.providers[canonicalPauseProvider(provider)]
	return st == nil || !st.paused || (st.probe == 0 && !c.clock.Now().Before(st.deadline))
}

type Permit struct {
	c        *PauseCoordinator
	provider string
	role     string
	gen      uint64
	token    uint64
	once     sync.Once
}

func (p *Permit) Probe() bool { return p.token != 0 }

func (p *Permit) Provider() string { return p.provider }

func (c *PauseCoordinator) Acquire(ctx context.Context, provider, role string) (*Permit, error) {
	provider = canonicalPauseProvider(provider)
	for {
		if err := shutdown.WaitErr(ctx); err != nil {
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
		case <-shutdown.Done(ctx):
		case <-changed:
		case <-timerC:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (c *PauseCoordinator) TryAcquire(provider, role string) (p *Permit, ok bool) {
	p, _, _ = c.tryAcquire(canonicalPauseProvider(provider), role)
	return p, p != nil
}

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

func (p *Permit) Release() {
	p.once.Do(func() { p.c.release(p) })
}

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

func (c *PauseCoordinator) release(p *Permit) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.endProbe(p) {
		c.broadcast()
	}
}

func (c *PauseCoordinator) endProbe(p *Permit) bool {
	st := c.state(p.provider)
	if p.token == 0 || st.probe != p.token {
		return false
	}
	st.probe = 0
	return true
}

func (c *PauseCoordinator) success(p *Permit) {
	c.mu.Lock()
	st := c.state(p.provider)
	ended := c.endProbe(p)
	if !ended || !st.paused || st.gen != p.gen {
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

func (c *PauseCoordinator) quota(p *Permit, qe *QuotaError) {
	c.mu.Lock()
	st := c.state(p.provider)
	now := c.clock.Now()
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

func utcOrZero(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC()
}
