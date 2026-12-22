package factory

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
)

type WorkResult int

const (
	WorkMerged WorkResult = iota
	WorkHandoff
	WorkEscalated
	WorkFailed
	WorkCanceled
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
	}
	return fmt.Sprintf("WorkResult(%d)", int(r))
}

func (r WorkResult) Failed() bool {
	return r == WorkEscalated || r == WorkFailed
}

type WorkFunc func(ctx context.Context, slot int, issue github.Issue) WorkResult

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
			if ctx.Err() != nil {
				break
			}
			res = res.Combine(step(ctx))
		}
		return res
	}
}

type Report struct {
	DiscoveryFailed bool
	Dispatched      int
	Succeeded       int
	Failed          int
	IdleFailed      bool
	QuotaExhausted  []string
}

func (r *Report) AnyFailed() bool {
	return r.DiscoveryFailed || r.Failed > 0 || r.IdleFailed || len(r.QuotaExhausted) > 0
}

type Result struct {
	Report *Report
	Failed bool
}

type Gate interface {
	DispatchReady() (ready bool, changed <-chan struct{}, next time.Time)
	ExhaustedProviders() []string
}

type workerDone struct {
	public      bool
	reopenCount int
	slot        int
	issue       int
	result      WorkResult
}

type Pool struct {
	HoldFailedIssues bool
	Merged           map[int]int
	Slots            int
	Poll             time.Duration
	Once             bool
	Logger           *slog.Logger
	FetchClaims      func(ctx context.Context) (map[int]string, error)
	FetchIssues      func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error)
	Work             WorkFunc
	OnIdle           func(ctx context.Context) IdleResult
	Now              func() time.Time
	Gate             Gate
	Resume           *ResumeOptions
}

func (p *Pool) dispatchReady() (bool, <-chan struct{}, time.Time) {
	if p.Gate == nil {
		return true, nil, time.Time{}
	}
	return p.Gate.DispatchReady()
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

	claims := &slotClaims{issues: make(map[int]int), busy: make([]bool, slots+1)}
	cooldowns := make(map[int]time.Time)
	doneCh := make(chan workerDone, slots)
	resumeDone := p.startResume(ctx, logger, claims, doneCh)

	batchDone := false
	ctxDone := ctx.Done()
	var report Report
	dispatchPaused := false

	finish := func(d workerDone) {
		if d.result == WorkMerged && p.Merged != nil {
			p.Merged[d.issue] = d.reopenCount
		}
		claims.release(d.issue, d.slot)
		if d.result == WorkFailed && !p.Once && (p.HoldFailedIssues || d.public) {
			cooldowns[d.issue] = time.Time{}
			logger.Warn("issue held after failure until restart", "slot", d.slot, "issue", d.issue)
		} else if d.result == WorkFailed && !p.Once {
			until := now().Add(p.Poll)
			cooldowns[d.issue] = until
			logger.Warn("issue placed on cooldown after failure",
				"slot", d.slot, "issue", d.issue, "until", until.Format(time.RFC3339))
		}
		switch d.result {
		case WorkMerged, WorkHandoff:
			report.Succeeded++
		case WorkFailed, WorkEscalated:
			report.Failed++
		}
		logger.Info("slot released", "slot", d.slot, "issue", d.issue,
			"result", d.result.String(), "failed", d.result.Failed(), "active", claims.count())
	}
	result := func() Result {
		if !p.Once {
			return Result{}
		}
		report.QuotaExhausted = p.exhaustedProviders()
		res := Result{Failed: report.AnyFailed()}
		if ctx.Err() == nil {
			res.Report = &report
		}
		return res
	}

	for {
		select {
		case d := <-doneCh:
			finish(d)
			continue
		default:
		}
		stopping := ctx.Err() != nil
		if stopping {
			if resumeDone != nil {
				<-resumeDone
				resumeDone = nil
			}
			if claims.count() == 0 {
				return result()
			}
		}
		if p.Once && batchDone && claims.count() == 0 {
			report.IdleFailed = p.idle(ctx, claims).Failed
			return result()
		}

		var pauseChanged <-chan struct{}
		var pauseUntil time.Time
		paused := false
		if !stopping && !batchDone && claims.count() < slots {
			var ready bool
			ready, pauseChanged, pauseUntil = p.dispatchReady()
			paused = !ready
			switch {
			case paused && !dispatchPaused:
				attrs := []any{"active", claims.count()}
				if !pauseUntil.IsZero() {
					attrs = append(attrs, "next_attempt", pauseUntil.UTC().Format(time.RFC3339))
				}
				logger.Info("dispatch paused: coder provider quota", attrs...)
			case !paused && dispatchPaused:
				logger.Info("dispatch resumed after quota pause", "active", claims.count())
			}
			dispatchPaused = paused
		}

		waitPoll := false
		if !stopping && !batchDone && !paused && claims.count() < slots {
			dispatched, ok := p.dispatch(ctx, logger, now(), claims, cooldowns, doneCh)
			if p.Once {
				batchDone = true
				report.Dispatched = dispatched
				if !ok && ctx.Err() == nil {
					report.DiscoveryFailed = true
				}
				if dispatched == 0 {
					if ok {
						logger.Info("no workable open issues (--once)")
						report.IdleFailed = p.idle(ctx, claims).Failed
					}
					return result()
				}
				continue
			}
			if dispatched > 0 && claims.count() < slots {
				continue
			}
			waitPoll = claims.count() < slots
			if dispatched == 0 && ok {
				logger.Info("no workable open issues", "active", claims.count(), "wait", p.Poll.String())
				if claims.count() == 0 && p.idle(ctx, claims).Changed {
					continue
				}
			}
		}

		var tick <-chan time.Time
		var timer *time.Timer
		switch {
		case waitPoll:
			timer = time.NewTimer(p.Poll)
			tick = timer.C
		case paused && !pauseUntil.IsZero():
			timer = time.NewTimer(max(pauseUntil.Sub(now()), time.Millisecond))
			tick = timer.C
		}
		select {
		case d := <-doneCh:
			finish(d)
		case <-pauseChanged:
		case <-tick:
		case <-ctxDone:
			logger.Info("shutdown requested; waiting for active workers", "active", claims.count())
			ctxDone = nil
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (p *Pool) idle(ctx context.Context, slots *slotClaims) IdleResult {
	if p.OnIdle == nil || ctx.Err() != nil || !slots.startIdle() {
		return IdleResult{}
	}
	defer slots.endIdle()
	return p.OnIdle(ctx)
}

func (p *Pool) dispatch(
	ctx context.Context,
	logger *slog.Logger,
	now time.Time,
	slots *slotClaims,
	cooldowns map[int]time.Time,
	doneCh chan<- workerDone,
) (int, bool) {
	free := slots.free()
	if free <= 0 {
		return 0, true
	}

	claims, err := p.FetchClaims(ctx)
	if ctx.Err() != nil {
		logger.Info("discovery canceled; dispatching no work")
		return 0, false
	}
	if err != nil {
		p.logFetchFailure(logger, "open PR claim fetch failed", err)
		return 0, false
	}

	exclude := slots.excluded()
	for n, until := range cooldowns {
		if until.IsZero() || now.Before(until) {
			exclude[n] = true
		} else {
			delete(cooldowns, n)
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

	issues, err := p.FetchIssues(ctx, exclude, free)
	if ctx.Err() != nil {
		logger.Info("discovery canceled; dispatching no work")
		return 0, false
	}
	if err != nil {
		p.logFetchFailure(logger, "issue fetch failed", err)
		return 0, false
	}

	started := 0
	for _, issue := range issues {
		if started >= free || ctx.Err() != nil {
			break
		}
		if exclude[issue.Number] {
			continue
		}
		slots.mu.Lock()
		slot := slots.available(issue.Number)
		if slot != 0 && ctx.Err() == nil {
			slots.reserve(issue.Number, slot)
		} else {
			slot = 0
		}
		slots.mu.Unlock()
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
			doneCh <- workerDone{public: issue.PublicApprovalRequired, slot: slot, issue: issue.Number, reopenCount: issue.ReopenCount, result: p.Work(ctx, slot, issue)}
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
