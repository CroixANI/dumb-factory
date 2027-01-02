package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/store"
)

type ReadyRepairFunc func(context.Context, int, *PendingReadyPR, readypr.Repair) readypr.Outcome

type PendingReadyPR struct {
	observer *readyPRObserver
	issue    int
	registry *prRegistry
	trace    *runTrace
	coder    *config.AgentConfig
	gate     *providerGate
	repair   ReadyRepairFunc
	lastCI   github.FailedRunAttempt
	slot     int
	once     sync.Once
}

func (p *PendingReadyPR) Observe(ctx context.Context) readypr.Observation {
	ctx = withTrace(ctx, p.trace)
	o := p.observer.observe(ctx)
	result := readypr.Observation{
		Terminal: o.terminal, After: o.after, Err: o.err, Hold: o.hold, Provisional: o.provisional || o.err != nil,
	}
	if o.terminal == PRMerged {
		p.trace.observeMerge(o.snapshot)
	}
	if o.terminal == "" {
		p.trace.observeCI(o.snapshot, o.ci)
	}
	switch {
	case o.conflict:
		result.Repair = readypr.Repair{Head: o.snapshot.HeadSHA, Conflict: true}
	case !o.snapshot.Conflicting() && o.failed != nil && *o.failed != p.lastCI:
		result.Repair = readypr.Repair{Head: o.snapshot.HeadSHA, Failed: o.failed}
	}
	p.lastCI = github.FailedRunAttempt{}
	if o.clean && result.Repair.Head == "" && (p.observer.updateSettling() || p.observer.updateBehind(ctx, o.snapshot)) {
		result.After = p.observer.delay(true)
	}
	return result
}

func (p *PendingReadyPR) CoderReady() (bool, time.Time) {
	if p.coder == nil {
		return true, time.Time{}
	}
	return p.gate.canStart(p.coder)
}

func (p *PendingReadyPR) Assign(slot int) {
	p.slot = slot
	p.trace.waitInSlot(slot)
}

func (p *PendingReadyPR) Repair(ctx context.Context, slot int, request readypr.Repair) readypr.Outcome {
	p.trace.repairStarted(slot, p.observer.pr.url, request.Head, repairReason(request))
	outcome := p.repair(ctx, slot, p, request)
	if outcome == "" {
		p.observer.conflictHead = ""
		if request.Failed != nil && p.observer.state.isExpectedHead(request.Head) {
			p.lastCI = *request.Failed
		}
		p.trace.readyAgain(p.observer.pr.url, p.observer.state.currentHead(), p.slot)
	}
	return outcome
}

func repairReason(request readypr.Repair) string {
	switch {
	case request.Conflict:
		return store.RetryCauseConflict
	case request.Failed != nil:
		return store.ReasonCIFailure
	}
	return ""
}

func (p *PendingReadyPR) Finish(outcome readypr.Outcome) {
	p.once.Do(func() {
		result := ResultFailed
		switch outcome {
		case readypr.Escalated:
			result = ResultEscalated
		case readypr.HandedOff:
			result = ResultHandoff
		case readypr.Merged:
			result = ResultMerged
		case readypr.Canceled:
			result = ResultCanceled
		}
		p.trace.deliveryOutcome(string(outcome))
		p.trace.finishIssue(result)
		p.registry.release(p.observer.pr.url)
	})
}

func (w *issueWorker) transferReady(ctx context.Context, issue int, pr publishedPR, state *prRepairState, attributed bool,
	read func(context.Context, string, string) (github.PRSnapshot, error), cleanup func() error,
) (Result, bool) {
	handoff := readypr.FromContext(ctx)
	if handoff == nil || handoff.Accept == nil || w.repairReady == nil || w.registry == nil || pr.draft || state.externalHead != "" {
		return 0, false
	}
	snap, err := readPRSnapshot(ctx, pr, read)
	if err != nil {
		return 0, false
	}
	if attributed {
		labels, eligible := readyRepairLabels(snap)
		if !eligible {
			return 0, false
		}
		pr.recoveredLabels = labels
	}
	if pr.admit(snap, state.expectedHead) != nil {
		return 0, false
	}
	id := readypr.Identify(pr.repo, snap.Number)
	if !handoff.Accept(id) {
		return 0, false
	}
	if err := cleanup(); err != nil {
		handoff.Quarantine(fmt.Errorf("issue #%d PR %s: %w", issue, pr.url, err))
		return ResultFailed, true
	}
	if ctx.Err() != nil {
		return ResultCanceled, true
	}
	w.watchReady(ctx, handoff, id, issue, pr, state)
	return ResultTransferred, true
}

func (w *issueWorker) watchReady(ctx context.Context, handoff *readypr.Handoff, id readypr.Identity, issue int, pr publishedPR, state *prRepairState) {
	tr := traceFrom(ctx)
	tr.releaseSlot()
	client := github.NewClient(nil)
	handoff.PR = id
	handoff.Monitor = &PendingReadyPR{
		repair:   w.repairReady,
		observer: w.readyObserver(pr, state, client, issue),
		issue:    issue, registry: w.registry, trace: tr, coder: pinnedCoder(ctx), gate: w.gate,
	}
}

func (w *issueWorker) transferHeld(ctx context.Context, logger *slog.Logger, issue int, repairer *conflictRepairer, cleanup func() error) func(github.PRSnapshot) heldTransfer {
	handoff := readypr.FromContext(ctx)
	if handoff == nil || handoff.AcceptHeld == nil || w.repairReady == nil || w.registry == nil {
		return nil
	}
	reported := false
	return func(snap github.PRSnapshot) heldTransfer {
		pr := repairer.publication()
		pr.draft = false
		id := readypr.Identify(pr.repo, snap.Number)
		if pr.verifyIdentity(snap) != nil || !handoff.AcceptHeld(id) {
			return heldTransferRefused
		}
		if err := cleanup(); err != nil {
			if !reported {
				logger.Warn("PR waits for a person but keeps its slot: the worktree could not be cleaned up", "pr_url", pr.url, "err", err)
				reported = true
			}
			return heldTransferRetry
		}
		w.watchReady(ctx, handoff, id, issue, pr, repairer.prRepairState)
		return heldTransferDone
	}
}
