// Package factory coordinates the bounded pool of worker slots: it discovers
// workable issues, dispatches them, collects results, applies failure
// cooldowns, aggregates the single --once batch and runs idle coordination.
//
// The package knows nothing about workers, publication, review or release
// work. Callers inject those as functions and compose them at the root, so
// delivery and release code can stay independent of this package.
package factory

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"dumb-factory/internal/github"
)

// WorkResult is the terminal state of one worker.
type WorkResult int

const (
	// WorkMerged means the issue's PR was merged.
	WorkMerged WorkResult = iota
	// WorkHandoff means automated review reached its round limit and the
	// Draft PR was handed off to a human as a normal outcome.
	WorkHandoff
	// WorkEscalated means a technical failure was escalated to a human. The
	// open Draft PR claims the issue, so no failure cooldown applies, but a
	// --once batch still reports it as a failure.
	WorkEscalated
	// WorkFailed means the worker failed, including a PR closed without
	// merge. Continuous mode retries it after a cooldown.
	WorkFailed
	// WorkCanceled means shutdown interrupted the attempt.
	WorkCanceled
)

// String returns a human-readable name for the result.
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

// Failed reports whether r is an operational failure for --once reporting.
func (r WorkResult) Failed() bool {
	return r == WorkEscalated || r == WorkFailed
}

// WorkFunc processes one issue in the given slot and reports its terminal
// result. It must return promptly once ctx is canceled and must release all
// per-issue resources (worktree) before returning.
type WorkFunc func(ctx context.Context, slot int, issue github.Issue) WorkResult

// IdleResult reports one idle reconciliation pass.
type IdleResult struct {
	// Changed reports that GitHub state changed (a Feature or Milestone was
	// closed), so continuous mode re-evaluates work immediately.
	Changed bool
	// Failed reports an operational failure (a failed query or write).
	Failed bool
}

// Combine merges two results: either side may report a change or a failure.
func (r IdleResult) Combine(other IdleResult) IdleResult {
	return IdleResult{
		Changed: r.Changed || other.Changed,
		Failed:  r.Failed || other.Failed,
	}
}

// CombineIdle runs every idle step in order while ctx is live and merges
// their results.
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

// Report aggregates the single --once batch.
type Report struct {
	DiscoveryFailed bool
	Dispatched      int
	Succeeded       int
	Failed          int
	IdleFailed      bool
	// QuotaExhausted lists providers that reached their quota in the batch
	// as provider@reset. A quota failure always fails the batch.
	QuotaExhausted []string
}

// AnyFailed reports whether the batch had an operational failure.
func (r *Report) AnyFailed() bool {
	return r.DiscoveryFailed || r.Failed > 0 || r.IdleFailed || len(r.QuotaExhausted) > 0
}

// Result is the outcome of Pool.Run. The caller maps it to output and an
// exit code.
type Result struct {
	// Report is present only for a normally completed single batch.
	Report *Report
	// Failed reports that a --once batch had an operational failure: failed
	// discovery, a failed or escalated worker, or failed idle reconciliation.
	Failed bool
}

// Gate lets an external policy suspend dispatch and report quota exhaustion.
// DispatchReady may also run on the mailbox goroutine. Neither method may block. A nil
// Gate never suspends dispatch and reports no exhaustion.
type Gate interface {
	// DispatchReady reports whether new issues may be dispatched. While it is
	// not, it returns a channel closed on the next change and the time of the
	// next attempt (zero when unknown).
	DispatchReady() (ready bool, changed <-chan struct{}, next time.Time)
	// ExhaustedProviders lists the providers that reached their quota in a
	// --once batch, as provider@reset.
	ExhaustedProviders() []string
}

// workerDone is sent by a worker goroutine to the coordinator when it exits.
type workerDone struct {
	public      bool
	reopenCount int
	slot        int
	issue       int
	result      WorkResult
}

// Pool coordinates discovery, cooldowns and worker completion. The resume
// mailbox shares the slot and issue registry with discovery and idle work.
// Set the fields before Run and do not change them afterwards.
type Pool struct {
	// HoldFailedIssues excludes failed issue numbers from discovery until restart.
	HoldFailedIssues bool
	// Merged holds reopen counts at dispatch for issues merged in this run.
	// Run writes it on the coordinator goroutine; FetchIssues may read it on
	// the same goroutine. It may be nil.
	Merged map[int]int
	// Slots is the number of worker slots; values below one mean one.
	Slots  int
	Poll   time.Duration
	Once   bool
	Logger *slog.Logger
	// FetchClaims and FetchIssues query GitHub. They receive the Run
	// context so shutdown cancels a pending query.
	FetchClaims func(ctx context.Context) (map[int]string, error)
	FetchIssues func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error)
	Work        WorkFunc
	// OnIdle, when non-nil, runs idle-time reconciliation while no worker is
	// active and no new issue was dispatched. When it changed GitHub state the
	// coordinator re-evaluates immediately. A failure only affects the --once
	// result; continuous mode relies on the reconciler's own cooldowns.
	OnIdle func(ctx context.Context) IdleResult
	// Now returns the current time; defaults to time.Now.
	Now func() time.Time
	// Gate, when non-nil, suspends dispatch while the coder provider is
	// paused (continuous mode) and reports quota exhaustion under Once.
	Gate Gate
	// Resume enables explicit admissions in continuous mode.
	Resume *ResumeOptions
}

// dispatchReady consults the gate, treating a nil gate as always ready.
func (p *Pool) dispatchReady() (bool, <-chan struct{}, time.Time) {
	if p.Gate == nil {
		return true, nil, time.Time{}
	}
	return p.Gate.DispatchReady()
}

// exhaustedProviders consults the gate, treating a nil gate as empty.
func (p *Pool) exhaustedProviders() []string {
	if p.Gate == nil {
		return nil
	}
	return p.Gate.ExhaustedProviders()
}

// Run executes the coordinator loop until ctx is canceled (or, under Once,
// until the single batch finishes). It always waits for every dispatched
// worker to return before returning itself. Under Once it aggregates the
// batch and returns the final report only after idle reconciliation, so
// the caller's exit log is always the last pool message. The batch retains
// completed failures even when shutdown happens before the pool receives
// them.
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
		slots = 1
	}

	claims := &slotClaims{issues: make(map[int]int), busy: make([]bool, slots+1)}
	cooldowns := make(map[int]time.Time)
	doneCh := make(chan workerDone, slots)
	resumeDone := p.startResume(ctx, logger, claims, doneCh)

	batchDone := false // under once: the single batch was already attempted
	ctxDone := ctx.Done()
	var report Report
	dispatchPaused := false // the last loop found the coder provider paused

	finish := func(d workerDone) {
		if d.result == WorkMerged && p.Merged != nil {
			p.Merged[d.issue] = d.reopenCount
		}
		claims.release(d.issue, d.slot)
		// Escalated issues keep an open Draft PR that claims them, so only
		// plain failures cool down. Under once nothing is ever retried.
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
		// Apply completions before retrying discovery or considering idle work.
		select {
		case d := <-doneCh:
			finish(d)
			continue
		default:
		}
		stopping := ctx.Err() != nil
		if stopping {
			// Join admission before deciding that the pool has drained. A
			// reservation already past its cancellation check can still add
			// a worker while the mailbox is shutting down.
			if resumeDone != nil {
				<-resumeDone
				resumeDone = nil
			}
			if claims.count() == 0 {
				return result()
			}
		}
		if p.Once && batchDone && claims.count() == 0 {
			// The dispatched batch drained: reconcile once before exiting.
			report.IdleFailed = p.idle(ctx, claims).Failed
			return result()
		}

		// While the coder provider is paused, neither discovery nor idle work
		// runs: the coordinator sleeps until a worker finishes, the pause
		// changes, the next attempt is due or shutdown. Active workers keep
		// their slots and keep monitoring their PRs.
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

		// waitPoll reports whether to wake up after poll to try dispatching.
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
					// Idle reconciliation runs only after successful discovery.
					if ok {
						logger.Info("no workable open issues (--once)")
						report.IdleFailed = p.idle(ctx, claims).Failed
					}
					return result()
				}
				continue
			}
			// Retry immediately if slots are still free and work was found;
			// otherwise wait for the next poll tick or a finished worker.
			if dispatched > 0 && claims.count() < slots {
				continue
			}
			waitPoll = claims.count() < slots
			if dispatched == 0 && ok {
				logger.Info("no workable open issues", "active", claims.count(), "wait", p.Poll.String())
				if claims.count() == 0 && p.idle(ctx, claims).Changed {
					// Lifecycle work changed GitHub state: re-evaluate now.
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
			// Workers share ctx and are already canceled; stop selecting on
			// the closed channel and keep draining doneCh until all exit.
			ctxDone = nil
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// idle invokes OnIdle when set and ctx is still live and returns its result.
// It must only be called with zero active workers.
func (p *Pool) idle(ctx context.Context, slots *slotClaims) IdleResult {
	if p.OnIdle == nil || ctx.Err() != nil || !slots.startIdle() {
		return IdleResult{}
	}
	defer slots.endIdle()
	return p.OnIdle(ctx)
}

// dispatch fetches open-PR claims and workable issues once and starts up to
// the number of free slots workers. It returns how many workers were started
// and whether the GitHub fetches succeeded. Once ctx is canceled (including
// during a fetch) it starts no worker and reports no successful discovery.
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
		// Never dispatch without claim info: it could duplicate an open PR.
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

// logFetchFailure logs a failed discovery fetch. Only continuous mode schedules
// a retry after the poll interval, so only it announces a backoff; --once
// never retries and must not promise one.
func (p *Pool) logFetchFailure(logger *slog.Logger, msg string, err error) {
	if p.Once {
		logger.Error(msg+" (--once); not retrying", "err", err)
		return
	}
	logger.Error(msg+"; backing off", "err", err, "wait", p.Poll.String())
}
