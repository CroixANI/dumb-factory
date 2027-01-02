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

type PauseCallStatus struct {
	Available bool
	RetryAt   time.Time
}

type PauseCall struct {
	Provider string
	Role     string
	Agent    config.AgentRole
	Model    string

	Transport string
}

func (call PauseCall) resolvesModel() bool { return call.Transport == "acp" }

type ModelSelection struct {
	Provider string
	Model    string
}

type earlyGrant struct {
	model string
}

type providerPause struct {
	paused   bool
	deadline time.Time
	resetAt  time.Time
	reason   string
	backoff  time.Duration
	probe    uint64
	gen      uint64
	episode  uint64

	grants      map[config.AgentRole]*earlyGrant
	admitted    map[string]bool
	limited     map[string]bool
	modelResets map[string]time.Time
}

type PauseCoordinator struct {
	clock    Clock
	logger   *slog.Logger
	observer PauseObserver
	initial  time.Duration
	max      time.Duration

	mu        sync.Mutex
	providers map[string]*providerPause
	selected  map[config.AgentRole]ModelSelection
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
		selected:  map[config.AgentRole]ModelSelection{},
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
		st = &providerPause{modelResets: map[string]time.Time{}}
		c.providers[provider] = st
	}
	return st
}

func (c *PauseCoordinator) broadcast() {
	close(c.changed)
	c.changed = make(chan struct{})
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
	return c.AvailableCall(PauseCall{Provider: provider})
}

func (c *PauseCoordinator) AvailableCall(call PauseCall) bool {
	return c.CallStatus(call).Available
}

func (c *PauseCoordinator) CallStatus(call PauseCall) PauseCallStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.providers[canonicalPauseProvider(call.Provider)]
	if st == nil {
		return PauseCallStatus{Available: true}
	}
	kind, retryAt := st.admission(call, c.clock.Now())
	return PauseCallStatus{Available: kind != admitNone, RetryAt: retryAt}
}

func (c *PauseCoordinator) SelectModel(agent config.AgentRole, provider, model string) {
	c.SelectModels(map[config.AgentRole]ModelSelection{agent: {Provider: provider, Model: model}})
}

func (c *PauseCoordinator) SelectModels(selections map[config.AgentRole]ModelSelection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now()
	for agent, next := range selections {
		next.Provider = canonicalPauseProvider(next.Provider)
		c.selectModel(agent, next, now)
	}
	c.broadcast()
}

func (c *PauseCoordinator) selectModel(agent config.AgentRole, next ModelSelection, now time.Time) {
	previous, known := c.selected[agent]
	c.selected[agent] = next
	if !known || previous == next {
		return
	}
	delete(c.state(previous.Provider).grants, agent)
	st := c.state(next.Provider)
	if previous.Provider == next.Provider && st.acceptsGrant(next.Model, now) {
		st.grants[agent] = &earlyGrant{model: next.Model}
	}
}

func (st *providerPause) acceptsGrant(model string, now time.Time) bool {
	return st.paused && now.Before(st.deadline) && model != "" &&
		!st.limited[model] && !st.admitted[model]
}

func (st *providerPause) granted(call PauseCall) bool {
	grant := st.grants[call.Agent]
	return grant != nil && grant.model == call.Model
}

type admissionKind int

const (
	admitNone admissionKind = iota
	admitOpen
	admitRecovery
	admitModel
	admitEarly
)

func (st *providerPause) admission(call PauseCall, now time.Time) (admissionKind, time.Time) {
	if reset := st.modelResets[call.Model]; now.Before(reset) && (call.Model != "" || call.resolvesModel()) {
		if st.paused && st.deadline.After(reset) && !st.granted(call) {
			reset = st.deadline
		}
		return admitNone, reset
	}
	if !st.paused {
		return admitOpen, time.Time{}
	}
	if st.probe == 0 && !now.Before(st.deadline) {
		return admitRecovery, time.Time{}
	}
	if st.admitted[call.Model] {
		return admitModel, time.Time{}
	}
	if st.probe != 0 {
		return admitNone, time.Time{}
	}
	if st.granted(call) {
		return admitEarly, time.Time{}
	}
	return admitNone, st.deadline
}

type Permit struct {
	c       *PauseCoordinator
	call    PauseCall
	kind    admissionKind
	gen     uint64
	episode uint64
	token   uint64
	grant   *earlyGrant
	model   string
	once    sync.Once
}

func (p *Permit) Probe() bool { return p.token != 0 }

func (p *Permit) Provider() string { return p.call.Provider }

func (p *Permit) Valid() bool {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	return p.valid(p.c.clock.Now())
}

func (p *Permit) valid(now time.Time) bool {
	st := *p.c.state(p.call.Provider)
	if p.token != 0 && st.probe == p.token {
		st.probe = 0
	}
	kind, _ := st.admission(p.call, now)
	return kind == p.kind
}

func (p *Permit) ValidFor(model string) bool {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	now := p.c.clock.Now()
	if !p.valid(now) {
		return false
	}
	if model == "" || model == p.call.Model || !p.call.resolvesModel() {
		return true
	}
	st := p.c.state(p.call.Provider)
	beforeDeadline := p.kind == admitEarly || p.kind == admitModel
	if now.Before(st.modelResets[model]) || beforeDeadline && st.limited[model] {
		st.limit(p.call.Model, st.modelResets[model], now)
		p.c.broadcast()
		return false
	}
	p.model = model
	return true
}

func (c *PauseCoordinator) Acquire(ctx context.Context, provider, role string) (*Permit, error) {
	return c.AcquireCall(ctx, PauseCall{Provider: provider, Role: role})
}

func (c *PauseCoordinator) AcquireCall(ctx context.Context, call PauseCall) (*Permit, error) {
	for {
		if err := shutdown.WaitErr(ctx); err != nil {
			return nil, err
		}
		p, changed, wait := c.tryAcquire(call)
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
	return c.TryAcquireCall(PauseCall{Provider: provider, Role: role})
}

func (c *PauseCoordinator) TryAcquireCall(call PauseCall) (p *Permit, ok bool) {
	p, _, _ = c.tryAcquire(call)
	return p, p != nil
}

func (c *PauseCoordinator) tryAcquire(call PauseCall) (*Permit, <-chan struct{}, time.Duration) {
	call.Provider = canonicalPauseProvider(call.Provider)
	c.mu.Lock()
	st := c.state(call.Provider)
	now := c.clock.Now()
	kind, retryAt := st.admission(call, now)
	if kind == admitNone {
		var wait time.Duration
		if !retryAt.IsZero() {
			wait = retryAt.Sub(now)
		}
		changed := c.changed
		c.mu.Unlock()
		return nil, changed, wait
	}
	p := &Permit{c: c, call: call, kind: kind, gen: st.gen}
	switch kind {
	case admitModel:
		p.episode = st.episode
	case admitEarly:
		p.episode = st.episode
		p.grant = st.grants[call.Agent]
	}
	if kind == admitOpen || kind == admitModel {
		c.mu.Unlock()
		return p, nil, 0
	}
	c.tokens++
	st.probe = c.tokens
	p.token = st.probe
	ev := PauseEvent{Kind: PauseEventProbe, Time: now.UTC(), Provider: call.Provider, Role: call.Role, Reason: st.reason, ResetAt: utcOrZero(st.resetAt)}
	c.broadcast()
	c.mu.Unlock()
	c.emit(ev)
	return p, nil, 0
}

func (p *Permit) Release() {
	p.once.Do(func() { p.c.release(p, false) })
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
		p.c.release(p, true)
	})
}

func (c *PauseCoordinator) release(p *Permit, used bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if grants := c.state(p.call.Provider).grants; used && p.grant != nil && grants[p.call.Agent] == p.grant {
		delete(grants, p.call.Agent)
	}
	if c.endProbe(p) {
		c.broadcast()
	}
}

func (c *PauseCoordinator) endProbe(p *Permit) bool {
	st := c.state(p.call.Provider)
	if p.token == 0 || st.probe != p.token {
		return false
	}
	st.probe = 0
	return true
}

func (c *PauseCoordinator) success(p *Permit) {
	c.mu.Lock()
	st := c.state(p.call.Provider)
	ended := c.endProbe(p)
	if p.grant != nil {
		if !st.limited[p.call.Model] && !st.limited[p.model] {
			st.admit(p.call.Model)
			st.admit(p.model)
		} else {
			st.limit(p.call.Model, st.modelResets[p.model], c.clock.Now())
		}
		c.broadcast()
		c.mu.Unlock()
		return
	}
	if !ended || !st.paused || st.gen != p.gen {
		if ended {
			c.broadcast()
		}
		c.mu.Unlock()
		return
	}
	now := c.clock.Now()
	ev := PauseEvent{Kind: PauseEventRecovered, Time: now.UTC(), Provider: p.call.Provider, Role: p.call.Role, Reason: st.reason}
	*st = providerPause{gen: st.gen + 1, episode: st.episode, modelResets: st.modelResets}
	c.broadcast()
	c.mu.Unlock()
	c.emit(ev)
}

func (st *providerPause) admit(model string) {
	if model != "" {
		st.admitted[model] = true
		st.retireGrants(model)
	}
}

func (st *providerPause) limit(model string, resetAt, now time.Time) {
	if st.limited != nil && model != "" {
		st.limited[model] = true
		delete(st.admitted, model)
		st.retireGrants(model)
	}
	if resetAt.After(now) && resetAt.After(st.modelResets[model]) {
		st.modelResets[model] = resetAt
	}
}

func (st *providerPause) retireGrants(model string) {
	for agent, grant := range st.grants {
		if grant.model == model {
			delete(st.grants, agent)
		}
	}
}

func (st *providerPause) recordQuota(resetAt, now time.Time, models ...string) {
	if !st.paused {
		st.episode++
		st.grants = map[config.AgentRole]*earlyGrant{}
		st.admitted = map[string]bool{}
		st.limited = map[string]bool{}
	}
	if !now.Before(st.deadline) {
		clear(st.grants)
	}
	for _, model := range models {
		if model != "" {
			st.limit(model, resetAt, now)
		}
	}
}

func (c *PauseCoordinator) quota(p *Permit, qe *QuotaError) {
	c.mu.Lock()
	st := c.state(p.call.Provider)
	now := c.clock.Now()
	role := p.call.Role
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
	modelOnly := st.paused && p.episode != 0 && p.episode == st.episode
	st.recordQuota(qe.ResetAt, now, p.call.Model, qe.Model)
	if modelOnly {
		c.broadcast()
		c.mu.Unlock()
		return
	}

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
	ev := PauseEvent{Kind: kind, Time: now.UTC(), Provider: p.call.Provider, Role: role, Reason: reason, NextAttempt: st.deadline.UTC(), ResetAt: utcOrZero(st.resetAt)}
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
