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
	Binary    string
}

func (call PauseCall) resolvesModel() bool { return call.Transport == "acp" }

type ModelSelection struct {
	Provider  string
	Model     string
	Transport string
	Binary    string
}

func (s ModelSelection) call() PauseCall {
	return PauseCall{Provider: s.Provider, Model: s.Model, Transport: s.Transport, Binary: s.Binary}
}

type earlyGrant struct {
	model    string
	verified string
}

func (g *earlyGrant) covers(model string) bool { return g.verified == "" || g.verified == model }

func (g *earlyGrant) rename(name, model string) {
	switch {
	case name != "":
		g.verified = ""
	case g.verified == "":
		g.verified = model
	}
	g.model = name
}

type modelName struct {
	binary string
	name   string
}

func (call PauseCall) modelName() modelName {
	return modelName{binary: call.Binary, name: call.Model}
}

type sessionName struct {
	agent config.AgentRole
	modelName
}

func (call PauseCall) sessionName() sessionName {
	return sessionName{agent: call.Agent, modelName: call.modelName()}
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
	provenNames map[string]bool
	provenCalls map[modelName]bool
	unconfirmed map[sessionName]bool
	modelResets map[string]time.Time
	resolved    map[modelName]string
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
		st = &providerPause{modelResets: map[string]time.Time{}, resolved: map[modelName]string{}}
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
	if !known {
		return
	}
	st := c.state(next.Provider)
	grant := st.grants[agent]
	if previous.Provider == next.Provider && st.sameModel(previous, next, grant) {
		if grant != nil {
			model, _ := st.modelOf(next.call())
			grant.rename(next.Model, model)
		}
		return
	}
	delete(c.state(previous.Provider).grants, agent)
	if previous.Provider == next.Provider && st.acceptsGrant(next, now) {
		st.grants[agent] = &earlyGrant{model: next.Model}
	}
}

func (st *providerPause) sameModel(previous, next ModelSelection, grant *earlyGrant) bool {
	if previous.Model == next.Model {
		return true
	}
	former, formerKnown := st.modelOf(previous.call())
	if grant != nil && grant.verified != "" {
		former, formerKnown = grant.verified, true
	}
	model, known := st.modelOf(next.call())
	return formerKnown && known && former == model
}

func (st *providerPause) acceptsGrant(next ModelSelection, now time.Time) bool {
	if next.Model == "" || !st.paused || !now.Before(st.deadline) {
		return false
	}
	model, known := st.modelOf(next.call())
	_, decided := st.provenNames[next.Model]
	return (known || !decided) && !st.limited[model] && !st.admitted[model]
}

func (st *providerPause) modelOf(call PauseCall) (model string, known bool) {
	if call.Model != "" || call.resolvesModel() {
		if model := st.resolved[call.modelName()]; model != "" {
			return model, true
		}
	}
	return call.Model, call.Model != "" && st.verifiedModel(call)
}

func (st *providerPause) verifiedModel(call PauseCall) bool {
	for name, model := range st.resolved {
		if name.binary == call.Binary && model == call.Model {
			return true
		}
	}
	return false
}

func (st *providerPause) resolvedName(name string) bool {
	for resolved := range st.resolved {
		if resolved.name == name {
			return true
		}
	}
	return false
}

func (st *providerPause) withheld(call PauseCall) bool {
	return call.resolvesModel() && st.unconfirmed[call.sessionName()]
}

func (st *providerPause) proven(call PauseCall) bool {
	if st.withheld(call) {
		return false
	}
	model, known := st.modelOf(call)
	switch {
	case known:
		return st.admitted[model]
	case call.resolvesModel():
		return st.admitted[model] || st.provenNames[model]
	}
	return st.admitted[model] && (st.provenCalls[call.modelName()] || !st.resolvedName(model))
}

func (st *providerPause) granted(call PauseCall) bool {
	grant := st.grants[call.Agent]
	model, _ := st.modelOf(call)
	return grant != nil && grant.model == call.Model && grant.covers(model) && !st.limited[model] && !st.withheld(call)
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
	model, _ := st.modelOf(call)
	if reset := st.modelResets[model]; now.Before(reset) {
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
	if st.proven(call) {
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
	covered earlyGrant
	model   string
	once    sync.Once

	unconfirmed bool
}

func (p *Permit) Probe() bool { return p.token != 0 }

func (p *Permit) Provider() string { return p.call.Provider }

func (p *Permit) Valid() bool {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	return p.valid(p.c.clock.Now())
}

func (p *Permit) valid(now time.Time) bool {
	return p.admission(now) == p.kind
}

func (p *Permit) admission(now time.Time) admissionKind {
	st := *p.c.state(p.call.Provider)
	st.unconfirmed = nil
	if p.token != 0 && st.probe == p.token {
		st.probe = 0
	}
	if p.grant != nil && st.grants[p.call.Agent] == p.grant {
		st.grants = map[config.AgentRole]*earlyGrant{p.call.Agent: &p.covered}
	}
	kind, _ := st.admission(p.call, now)
	return kind
}

func (p *Permit) ValidFor(model string) bool {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	now := p.c.clock.Now()
	if !p.call.resolvesModel() {
		return p.valid(now)
	}
	if model == "" {
		return p.validUnconfirmed(now)
	}
	st := p.c.state(p.call.Provider)
	p.model = model
	if name := p.call.modelName(); st.resolved[name] != model || st.withheld(p.call) {
		st.resolved[name] = model
		delete(st.unconfirmed, p.call.sessionName())
		p.c.broadcast()
	}
	kind := p.admission(now)
	if kind == p.kind || p.kind == admitEarly && kind == admitModel {
		return true
	}
	if p.grant != nil && st.limited[model] {
		st.provenNames[p.call.Model] = false
		st.retire(p)
	}
	return false
}

func (p *Permit) validUnconfirmed(now time.Time) bool {
	p.unconfirmed = true
	if !p.valid(now) {
		return false
	}
	if p.kind == admitEarly || p.kind == admitModel {
		p.c.state(p.call.Provider).unconfirmed[p.call.sessionName()] = true
		return false
	}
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
		p.covered = *p.grant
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
	if used {
		c.state(p.call.Provider).retire(p)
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
		model := st.calledModel(p)
		proven := !st.limited[model]
		if proven {
			st.admitted[model] = true
			st.provenCalls[p.call.modelName()] = true
		}
		st.provenNames[p.call.Model] = proven
		st.retire(p)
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
	*st = providerPause{gen: st.gen + 1, episode: st.episode, modelResets: st.modelResets, resolved: st.resolved}
	c.broadcast()
	c.mu.Unlock()
	c.emit(ev)
}

func (st *providerPause) calledModel(p *Permit) string {
	if p.model != "" {
		return p.model
	}
	if p.unconfirmed {
		return p.call.Model
	}
	model, _ := st.modelOf(p.call)
	return model
}

func (st *providerPause) retire(p *Permit) {
	if p.grant != nil && st.grants[p.call.Agent] == p.grant && p.covered.covers(st.calledModel(p)) {
		delete(st.grants, p.call.Agent)
	}
}

func (st *providerPause) limit(model string, resetAt, now time.Time) {
	st.limited[model] = true
	delete(st.admitted, model)
	if resetAt.After(now) && resetAt.After(st.modelResets[model]) {
		st.modelResets[model] = resetAt
	}
}

func (st *providerPause) recordQuota(p *Permit, qe *QuotaError, now time.Time) {
	if !st.paused {
		st.episode++
		st.grants = map[config.AgentRole]*earlyGrant{}
		st.admitted = map[string]bool{}
		st.limited = map[string]bool{}
		st.provenNames = map[string]bool{}
		st.provenCalls = map[modelName]bool{}
		st.unconfirmed = map[sessionName]bool{}
	}
	if !now.Before(st.deadline) {
		clear(st.grants)
	}
	st.provenNames[p.call.Model] = false
	st.retire(p)
	for _, model := range []string{st.calledModel(p), qe.Model} {
		if model != "" {
			st.limit(model, qe.ResetAt, now)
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
	st.recordQuota(p, qe, now)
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
