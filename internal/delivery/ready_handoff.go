package delivery

import (
	"context"
	"fmt"
	"sync"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

type ReadyReservation func(*PendingReadyPR)

type PendingReadyPR struct {
	observer *readyPRObserver
	issue    int
	registry *prRegistry
	trace    *runTrace
	complete func(readypr.Outcome)
	once     sync.Once
}

func (p *PendingReadyPR) Finish(outcome readypr.Outcome) {
	p.once.Do(func() {
		result := ResultFailed
		switch outcome {
		case readypr.Merged:
			result = ResultMerged
		case readypr.Canceled:
			result = ResultCanceled
		}
		p.trace.finishIssue(result)
		p.registry.release(p.observer.pr.url)
		p.complete(outcome)
	})
}

func (w *issueWorker) transferReady(ctx context.Context, issue int, pr publishedPR, state *prRepairState,
	read func(context.Context, string, string) (github.PRSnapshot, error), cleanup func() error,
) (Result, bool) {
	handoff := readypr.FromContext(ctx)
	if handoff == nil || w.reserveReady == nil || w.registry == nil || pr.draft || state.externalHead != "" {
		return 0, false
	}
	snap, err := readPRSnapshot(ctx, pr, read)
	if err != nil || pr.admit(snap, state.expectedHead) != nil {
		return 0, false
	}
	settle := w.reserveReady(ctx, pr.url)
	if settle == nil {
		return 0, false
	}
	if err := cleanup(); err != nil {
		handoff.Quarantine(fmt.Errorf("issue #%d PR %s: %w", issue, pr.url, err))
		settle(nil)
		return ResultFailed, true
	}
	if ctx.Err() != nil {
		settle(nil)
		return ResultCanceled, true
	}
	tr := traceFrom(ctx)
	tr.releaseSlot()
	pending := &PendingReadyPR{
		observer: newReadyPRObserver(pr, state, w.poll, github.NewClient(nil)),
		issue:    issue, registry: w.registry, trace: tr,
	}
	handoff.PR = readypr.Identify(pr.repo, snap.Number)
	handoff.Start = func(ctx context.Context, complete func(readypr.Outcome)) {
		pending.complete = complete
		if ctx.Err() != nil {
			settle(nil)
			pending.Finish(readypr.Canceled)
			return
		}
		settle(pending)
	}
	return ResultTransferred, true
}
