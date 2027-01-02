package factory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/shutdown"
)

type WorkResult int

const (
	WorkMerged WorkResult = iota
	WorkHandoff
	WorkEscalated
	WorkFailed
	WorkCanceled
	WorkTransferred
	WorkHeld
)

func (r WorkResult) String() string {
	switch r {
	case WorkMerged:
		return "merged"
	case WorkHandoff:
		return "handoff"
	case WorkEscalated:
		return "escalated"
	case WorkFailed:
		return "failed"
	case WorkCanceled:
		return "canceled"
	case WorkTransferred:
		return "ready-transferred"
	case WorkHeld:
		return "held"
	}
	return fmt.Sprintf("WorkResult(%d)", int(r))
}

func (r WorkResult) Failed() bool {
	return r == WorkEscalated || r == WorkFailed || r == WorkHeld
}

type WorkFunc func(ctx context.Context, slot int, issue github.Issue, published func(string)) WorkResult

type IdleResult struct {
	Changed bool
	Failed  bool
}

func (r IdleResult) Combine(other IdleResult) IdleResult {
	return IdleResult{
		Changed: r.Changed || other.Changed,
		Failed:  r.Failed || other.Failed,
	}
}

func CombineIdle(steps ...func(context.Context) IdleResult) func(context.Context) IdleResult {
	return func(ctx context.Context) IdleResult {
		var res IdleResult
		for _, step := range steps {
			if ctx.Err() != nil || shutdown.SchedulingStopped(ctx) {
				break
			}
			res = res.Combine(step(ctx))
		}
		return res
	}
}

type ShutdownState string

const (
	ShutdownNone    ShutdownState = "none"
	ShutdownDrained ShutdownState = "drained"
	ShutdownForced  ShutdownState = "forced"
)

type Report struct {
	DiscoveryFailed bool
	Dispatched      int
	Succeeded       int
	Failed          int
	Stopped         int
	IdleFailed      bool
	QuotaExhausted  []string
	Shutdown        ShutdownState
}

func (r *Report) AnyFailed() bool {
	return r.DiscoveryFailed || r.Failed > 0 || r.IdleFailed || len(r.QuotaExhausted) > 0 || r.Shutdown == ShutdownForced
}

func schedulingEnded(ctx, sched context.Context) bool {
	return ctx.Err() != nil || sched.Err() != nil || shutdown.SchedulingStopped(ctx)
}

func shutdownState(execution, scheduling context.Context) ShutdownState {
	switch {
	case shutdown.Forced(execution):
		return ShutdownForced
	case schedulingEnded(execution, scheduling):
		return ShutdownDrained
	}
	return ShutdownNone
}

type Result struct {
	Report *Report
	Failed bool
}

type Gate interface {
	DispatchReady() (ready bool, changed <-chan struct{}, next time.Time)
	ExhaustedProviders() []string
}

type claimCompletion struct {
	pr      readypr.Identity
	monitor readypr.Monitor
	owner   claimOwner
	result  WorkResult

	launchFailure error
	stopsDispatch bool
}

type poolRun struct {
	watchers  readyWatchers
	recovery  *readyRecovery
	claims    *slotClaims
	cooldowns map[int]time.Time
	report    Report
	paused    pausedIssues
}

type Pool struct {
	HoldFailedIssues bool
	MaxOpenIssuePRs  int
	Merged           map[int]int
	Slots            int
	Poll             time.Duration
	Once             bool
	Logger           *slog.Logger
	FetchClaims      func(ctx context.Context) ([]github.OpenPRClaim, error)
	RecoverReady     func(context.Context, github.OpenPRClaim) (*readypr.Recovered, error)
	UpdateArchives   func(context.Context)
	FetchIssues      func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error)
	Work             WorkFunc
	OnIdle           func(ctx context.Context) IdleResult
	SettleOutcomes   func(ctx context.Context)
	SettleEvery      time.Duration
	Now              func() time.Time
	Gate             Gate
	Resume           *ResumeOptions
	OnSlotQuarantine func()
	OnFreeSlotReason func(string)
}

func (p *Pool) openIssuePRLimit() int {
	if p.Once {
		return 0
	}
	return p.MaxOpenIssuePRs
}

func (p *Pool) dispatchReady() (bool, <-chan struct{}, time.Time) {
	if p.Gate == nil {
		return true, nil, time.Time{}
	}
	return p.Gate.DispatchReady()
}

type gateNotifier interface{ DispatchChanges() <-chan struct{} }

func (p *Pool) reportsGateChanges() bool {
	_, ok := p.Gate.(gateNotifier)
	return ok
}

func (p *Pool) gateChanges() <-chan struct{} {
	if gate, ok := p.Gate.(gateNotifier); ok {
		return gate.DispatchChanges()
	}
	return nil
}

func (p *Pool) exhaustedProviders() []string {
	if p.Gate == nil {
		return nil
	}
	return p.Gate.ExhaustedProviders()
}

func (p *Pool) Run(ctx context.Context) Result {
	logger := p.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := p.Now
	if now == nil {
		now = time.Now
	}
	slots := p.Slots
	if slots < 1 {
		slots = config.DefaultSlots
	}
	if err := config.ValidateSlots(slots); err != nil {
		logger.Error("invalid worker pool size", "err", err)
		return Result{Failed: true}
	}

	claims := newSlotClaims(slots)
	if !p.Once {
		claims.freeSlots.report = p.OnFreeSlotReason
		claims.freeSlots.capacity.limit = p.openIssuePRLimit()
		claims.keepSlots = p.openIssuePRLimit() == 0
	}
	execution := ctx
	if p.openIssuePRLimit() > 0 {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		claims.stopDispatch = func(err error) {
			if p.OnSlotQuarantine != nil {
				p.OnSlotQuarantine()
			}
			cancel(fmt.Errorf("%w: %w", errSlotQuarantined, err))
			logger.Error("Ready handoff cleanup failed; stopping dispatch", "err", err)
		}
	}
	sched, endScheduling := shutdown.WaitContext(ctx)
	defer endScheduling()
	defer p.trackGate(sched, claims, now)()
	defer p.startOutcomeSettlement(sched)()
	run := poolRun{claims: claims, cooldowns: make(map[int]time.Time)}
	run.watchers.claims = claims
	ctx = p.trackLaunches(ctx, claims)
	doneCh := make(chan claimCompletion, slots)
	var resumeDone <-chan struct{}
	if !p.Once && p.RecoverReady != nil {
		run.recovery = &readyRecovery{}
	} else {
		resumeDone = p.startResume(ctx, sched, logger, claims, doneCh)
	}

	batchDone := false
	ctxDone := sched.Done()
	dispatchPaused := false
	var nextDiscovery, nextArchives time.Time

	result := func() Result {
		state := shutdownState(execution, sched)
		if !p.Once {
			return Result{Failed: errors.Is(context.Cause(ctx), errSlotQuarantined) || state == ShutdownForced}
		}
		run.report.QuotaExhausted = p.exhaustedProviders()
		run.report.Shutdown = state
		return Result{Report: &run.report, Failed: run.report.AnyFailed()}
	}

	for {
		select {
		case d := <-doneCh:
			p.finish(&run, d, logger, now)
			nextDiscovery = time.Time{}
			continue
		default:
		}
		if terminal := run.watchers.poll(sched, logger, now); terminal != nil {
			p.finish(&run, *terminal, logger, now)
			nextDiscovery = time.Time{}
		}
		stopping := schedulingEnded(ctx, sched)
		if stopping {
			for len(run.watchers.rotation) > 0 {
				terminal := run.watchers.finish(run.watchers.rotation[0], readypr.Canceled)
				p.finish(&run, *terminal, logger, now)
			}
			if resumeDone != nil {
				<-resumeDone
				resumeDone = nil
			}
			if claims.drained() {
				return result()
			}
		}
		if p.Once && batchDone && claims.drained() {
			run.report.IdleFailed = p.idle(ctx, sched, &run, logger, now).Failed
			return result()
		}

		if !stopping && run.recoveryDue(now()) {
			blocked := run.awaitsRecovery()
			p.recoverReady(sched, &run, logger, now)
			if blocked && !run.awaitsRecovery() {
				if !run.recovery.started {
					run.recovery.started = true
					resumeDone = p.startResume(ctx, sched, logger, claims, doneCh)
				}
				nextDiscovery = time.Time{}
				continue
			}
		}
		blocked := run.awaitsRecovery()
		updatesArchives := func() bool {
			return p.UpdateArchives != nil && !p.Once && !stopping && !blocked && !claims.drained()
		}
		if updatesArchives() && !now().Before(nextArchives) {
			p.UpdateArchives(sched)
			nextArchives = now().Add(p.Poll)
		}
		pendingPRs := !stopping && (run.watchers.fillSlots(sched, blocked, logger) || run.watchers.awaitsReturned())

		var pauseChanged <-chan struct{}
		var pauseUntil time.Time
		paused := false
		canDispatch := !stopping && !blocked && !batchDone && claims.active() < slots
		gateChanged := p.gateChanges()
		var repairDue bool
		var repairWait pausedRepairs
		if !stopping && (canDispatch || claims.keepSlots) {
			var repair *readyWatch
			repair, repairWait = run.watchers.nextRepair()
			repairDue = repair != nil
		}
		if canDispatch || repairDue {
			var ready bool
			ready, pauseChanged, pauseUntil = p.observeGate(claims)
			paused = !ready
			switch {
			case paused && !dispatchPaused:
				attrs := []any{"active", claims.active()}
				if !pauseUntil.IsZero() {
					attrs = append(attrs, "next_attempt", pauseUntil.UTC().Format(time.RFC3339))
				}
				logger.Info("dispatch paused: coder provider quota", attrs...)
			case !paused && dispatchPaused:
				logger.Info("dispatch resumed after quota pause", "active", claims.active())
			}
			dispatchPaused = paused
		}

		canDispatch = canDispatch && !paused && !pendingPRs
		if repairDue && !paused {
			if p.admitRepair(ctx, sched, &run, logger, now, doneCh) {
				nextDiscovery = time.Time{}
			}
			continue
		}
		if canDispatch && run.paused.release() {
			nextDiscovery = time.Time{}
		}
		if canDispatch && !now().Before(nextDiscovery) {
			dispatched, ok := p.dispatch(ctx, sched, logger, now(), &run, doneCh)
			if p.Once {
				batchDone = true
				run.report.Dispatched = dispatched
				if !ok && !schedulingEnded(ctx, sched) {
					run.report.DiscoveryFailed = true
				}
				if dispatched == 0 {
					if ok {
						logger.Info("no workable open issues (--once)")
						run.report.IdleFailed = p.idle(ctx, sched, &run, logger, now).Failed
					}
					return result()
				}
				continue
			}
			if dispatched > 0 && claims.active() < slots {
				continue
			}
			canDispatch = claims.active() < slots
			nextDiscovery = now().Add(p.Poll)
			if dispatched == 0 && ok {
				if !claims.launchFailures.dispatchStopped() {
					logger.Info("no workable open issues", "active", claims.active(), "wait", p.Poll.String())
				}
				if p.idle(ctx, sched, &run, logger, now).Changed {
					nextDiscovery = time.Time{}
					continue
				}
			}
		}

		var tick <-chan time.Time
		var timer *time.Timer
		var delay time.Duration
		timed := true
		switch {
		case canDispatch:
			delay = max(nextDiscovery.Sub(now()), time.Millisecond)
		case paused && !pauseUntil.IsZero():
			delay = max(pauseUntil.Sub(now()), time.Millisecond)
		default:
			timed = false
		}
		wakeAt := func(deadline time.Time) {
			if until := deadline.Sub(now()); !timed || until < delay {
				delay, timed = until, true
			}
		}
		if deadline, ok := run.nextWatch(); ok && !stopping {
			wakeAt(deadline)
		}
		if updatesArchives() {
			wakeAt(nextArchives)
		}
		var skippedChanged <-chan struct{}
		if canDispatch && len(run.paused) != 0 {
			skippedChanged = gateChanged
			if retryAt := run.paused.retryAt(); !retryAt.IsZero() {
				wakeAt(retryAt)
			}
		}
		if repairWait.waiting {
			skippedChanged = gateChanged
			if !repairWait.retryAt.IsZero() {
				wakeAt(repairWait.retryAt)
			}
		}
		if timed {
			timer = time.NewTimer(delay)
			tick = timer.C
		}
		select {
		case d := <-doneCh:
			p.finish(&run, d, logger, now)
			nextDiscovery = time.Time{}
		case <-pauseChanged:
			nextDiscovery = time.Time{}
		case <-skippedChanged:
		case <-tick:
		case <-ctxDone:
			logger.Info("shutdown requested; waiting for active workers", "active", claims.active())
			ctxDone = nil
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (p *Pool) finish(run *poolRun, d claimCompletion, logger *slog.Logger, now func() time.Time) {
	if d.monitor != nil {
		next := run.claims.transferToPending
		if run.claims.keepSlots {
			next = run.claims.retainSlot
		}
		if owner, ok := next(d.owner, d.pr); ok {
			watch := run.watchers.add(owner, d.pr, d.monitor)
			run.watchers.setHeld(watch, run.claims.keepSlots && d.result == WorkTransferred, logger)
		}
		return
	}
	claim, ok := run.claims.retire(d.owner, d.result == WorkMerged)
	if !ok {
		return
	}
	if run.claims.keepSlots && claim.slot != 0 {
		run.watchers.recheckPending()
	}
	if d.result == WorkMerged && p.Merged != nil {
		p.Merged[d.owner.issue] = claim.reopenCount
	}
	failureHeld := d.result == WorkFailed && !p.Once && d.launchFailure == nil && (p.HoldFailedIssues || claim.public)
	if failureHeld || d.result == WorkHeld {
		run.cooldowns[d.owner.issue] = time.Time{}
		logger.Warn("issue held after failure until restart", "slot", claim.slot, "issue", d.owner.issue)
	} else if d.result == WorkFailed && !p.Once {
		until := now().Add(p.Poll)
		run.cooldowns[d.owner.issue] = until
		logger.Warn("issue placed on cooldown after failure",
			"slot", claim.slot, "issue", d.owner.issue, "until", until.Format(time.RFC3339))
		if d.stopsDispatch {
			logger.Error("dispatch stopped until restart: consecutive workers failed before starting an agent",
				"failures", maxLaunchFailures, "last_issue", d.owner.issue, "err", d.launchFailure)
		}
	}
	switch d.result {
	case WorkMerged, WorkHandoff:
		run.report.Succeeded++
	case WorkFailed, WorkEscalated, WorkHeld:
		run.report.Failed++
	case WorkCanceled:
		run.report.Stopped++
	}
	message := "slot released"
	if claim.quarantined {
		message = "slot quarantined"
	} else if claim.slot == 0 {
		message = "pending claim retired"
	}
	logger.Info(message, "slot", claim.slot, "issue", d.owner.issue,
		"result", d.result.String(), "failed", d.result.Failed(), "active", run.claims.active())
}

const defaultSettleEvery = time.Minute

func (p *Pool) startOutcomeSettlement(parent context.Context) func() {
	if p.SettleOutcomes == nil {
		return func() {}
	}
	every := p.SettleEvery
	if every <= 0 {
		every = p.Poll
	}
	if every <= 0 {
		every = defaultSettleEvery
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			p.SettleOutcomes(ctx)
			if p.Once {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		if !p.Once {
			cancel()
		}
		<-done
		cancel()
	}
}

func (run *poolRun) awaitsRecovery() bool {
	return run.recovery.blocksDispatch() && (run.claims.keepSlots || !run.recovery.started)
}

func (run *poolRun) recoveryDue(at time.Time) bool {
	return run.recovery.pending() && !at.Before(run.recovery.next)
}

func (run *poolRun) nextWatch() (time.Time, bool) {
	next, ok := run.watchers.deadline()
	if run.recovery.pending() && (!ok || run.recovery.next.Before(next)) {
		return run.recovery.next, true
	}
	return next, ok
}

func (p *Pool) idle(ctx, sched context.Context, run *poolRun, logger *slog.Logger, now func() time.Time) IdleResult {
	if p.OnIdle == nil || schedulingEnded(ctx, sched) || !run.claims.startIdle() {
		return IdleResult{}
	}
	defer run.claims.endIdle()
	if schedulingEnded(ctx, sched) {
		return IdleResult{}
	}
	done := make(chan IdleResult, 1)
	go func() { done <- p.OnIdle(ctx) }()
	for {
		var tick <-chan time.Time
		var timer *time.Timer
		if next, ok := run.nextWatch(); ok {
			timer = time.NewTimer(next.Sub(now()))
			tick = timer.C
		}
		select {
		case result := <-done:
			if timer != nil {
				timer.Stop()
			}
			return result
		case <-sched.Done():
			return <-done
		case <-tick:
		}
		if terminal := run.watchers.poll(sched, logger, now); terminal != nil {
			p.finish(run, *terminal, logger, now)
		}
		if !schedulingEnded(ctx, sched) && run.recoveryDue(now()) {
			p.recoverReady(sched, run, logger, now)
		}
	}
}

func (p *Pool) dispatch(
	ctx, sched context.Context,
	logger *slog.Logger,
	now time.Time,
	run *poolRun,
	doneCh chan<- claimCompletion,
) (int, bool) {
	slots := run.claims
	free := slots.free()
	if free <= 0 {
		return 0, true
	}
	if slots.launchFailures.dispatchStopped() {
		slots.discovered(nil)
		return 0, true
	}

	stopped := func() bool { return schedulingEnded(ctx, sched) }
	prs, err := p.FetchClaims(sched)
	if stopped() {
		logger.Info("discovery canceled; dispatching no work")
		return 0, false
	}
	if err != nil {
		slots.claimsFailed()
		p.logFetchFailure(logger, "open PR claim fetch failed", err)
		return 0, false
	}

	if run.recovery != nil {
		p.watchReady(sched, run, prs, logger, now)
		run.watchers.recheckReturned(prs)
		repairs, waiting := run.watchers.candidates()
		if len(repairs)+len(waiting) != 0 || run.awaitsRecovery() || run.watchers.awaitsReturned() {
			return 0, false
		}
	}

	limit := p.openIssuePRLimit()
	capacity := newPRCapacity(limit, prs)
	if limit > 0 {
		counted, reserved := slots.recordCapacity(capacity)
		free = min(free, limit-counted-reserved)
		if free <= 0 {
			logger.Info("open issue PR limit reached", "limit", limit, "prs", counted, "reservations", reserved)
			return 0, true
		}
	}

	claims := github.ClaimedIssueURLs(prs)
	exclude := slots.excluded()
	for n, until := range run.cooldowns {
		if until.IsZero() || now.Before(until) {
			exclude[n] = true
		} else {
			delete(run.cooldowns, n)
		}
	}
	claimed := make([]int, 0, len(claims))
	for n := range claims {
		if !exclude[n] {
			claimed = append(claimed, n)
		}
		exclude[n] = true
	}
	sort.Ints(claimed)
	for _, n := range claimed {
		logger.Debug("issue already has an open PR; skipping", "issue", n, "pr_url", claims[n])
	}

	var search discovery
	issues, err := p.FetchIssues(context.WithValue(sched, discoveryKey{}, &search), exclude, free)
	if stopped() {
		logger.Info("discovery canceled; dispatching no work")
		return 0, false
	}
	if err != nil {
		slots.discovered(nil)
		p.logFetchFailure(logger, "issue fetch failed", err)
		return 0, false
	}

	slots.discovered(&search)
	run.paused = search.pausedIssues
	started := 0
	for _, issue := range issues {
		if started >= free || stopped() {
			break
		}
		if exclude[issue.Number] {
			continue
		}
		slot, owner := slots.reserveNew(sched, issue, capacity)
		if slot == 0 {
			continue
		}
		exclude[issue.Number] = true
		started++

		logger.Info("picked issue",
			"slot", slot,
			"issue", issue.Number,
			"title", issue.Title,
			"labels", issue.LabelNames(),
			"milestone", issue.MilestoneTitle(),
		)
		go func(slot int, issue github.Issue) {
			var published func(string)
			if limit > 0 {
				published = func(url string) { slots.published(owner, url) }
			}
			slots.runWorker(ctx, owner, doneCh, func(ctx context.Context) WorkResult { return p.Work(ctx, slot, issue, published) })
		}(slot, issue)
	}
	return started, true
}

func (p *Pool) logFetchFailure(logger *slog.Logger, msg string, err error) {
	if p.Once {
		logger.Error(msg+" (--once); not retrying", "err", err)
		return
	}
	logger.Error(msg+"; backing off", "err", err, "wait", p.Poll.String())
}

var errSlotQuarantined = errors.New("worker slot quarantined")

func (s *slotClaims) runWorker(ctx context.Context, owner claimOwner, doneCh chan<- claimCompletion, work func(context.Context) WorkResult) {
	ctx, attempt := launch.Track(s.watchContext(ctx, owner), nil)
	var handoff readypr.Handoff
	accept := func(pr readypr.Identity) bool {
		return ctx.Err() == nil && !shutdown.SchedulingStopped(ctx) && s.acceptReady(owner, pr)
	}
	switch {
	case s.stopDispatch != nil:
		handoff.Accept = accept
		handoff.Quarantine = func(err error) { s.quarantine(owner, err) }
		ctx = readypr.WithHandoff(ctx, &handoff)
	case s.keepSlots:
		handoff.AcceptHeld = accept
		ctx = readypr.WithHandoff(ctx, &handoff)
	}
	event := claimCompletion{owner: owner, result: work(ctx)}
	if event.result == WorkTransferred {
		if handoff.Monitor == nil {
			event.result = WorkFailed
		} else {
			event.pr, event.monitor = handoff.PR, handoff.Monitor
		}
	}
	if event.result == WorkFailed {
		event.launchFailure = attempt.FailureBeforeStart()
		event.stopsDispatch = event.launchFailure != nil && s.launchFailures.record()
	}
	doneCh <- event
}

func readyResult(outcome readypr.Outcome) WorkResult {
	switch outcome {
	case readypr.Escalated:
		return WorkEscalated
	case readypr.HandedOff:
		return WorkHandoff
	case readypr.Merged:
		return WorkMerged
	case readypr.Canceled:
		return WorkCanceled
	default:
		return WorkFailed
	}
}
