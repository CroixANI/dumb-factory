package factory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"dumb-factory/internal/readypr"
)

const maxRecoveryReads = 5

type readyRecovery struct {
	settled  map[readypr.Identity]bool
	failures map[readypr.Identity]int
	next     time.Time
	released bool
	done     bool
}

func newReadyRecovery() *readyRecovery {
	return &readyRecovery{settled: make(map[readypr.Identity]bool)}
}

func (r *readyRecovery) pending() bool { return r != nil && !r.done }

func (r *readyRecovery) blocksDispatch() bool { return r != nil && !r.released }

func (r *readyRecovery) exhausted() bool {
	for _, failures := range r.failures {
		if failures < maxRecoveryReads {
			return false
		}
	}
	return len(r.failures) != 0
}

func (p *Pool) recoverReady(ctx context.Context, run *poolRun, r *readyRecovery, logger *slog.Logger, now func() time.Time) bool {
	err := p.recoverMonitors(ctx, run, r)
	r.next = now().Add(p.Poll)
	if ctx.Err() != nil {
		return false
	}
	r.done = err == nil
	if err != nil {
		p.logFetchFailure(logger, "Ready PR recovery incomplete", err)
	}
	if r.released || err != nil && !r.exhausted() {
		return false
	}
	r.released = true
	if err != nil {
		logger.Warn("dispatch continues without the Ready PRs that cannot be read; reading them again in the background",
			"prs", len(r.failures), "attempts", maxRecoveryReads)
	}
	return true
}

func (p *Pool) recoverMonitors(ctx context.Context, run *poolRun, r *readyRecovery) error {
	prs, err := p.FetchClaims(ctx)
	if err != nil {
		run.claims.claimsFailed()
		return err
	}
	if run.claims.freeSlots.report != nil {
		run.claims.recordCapacity(newPRCapacity(p.openIssuePRLimit(), prs))
	}
	var incomplete error
	failures := make(map[readypr.Identity]int)
	for _, pr := range prs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id := readypr.Identify(pr.Repo, pr.Number)
		if r.settled[id] || r.released && r.failures[id] == 0 {
			continue
		}
		watch, err := p.RecoverReady(ctx, pr)
		if err != nil {
			failures[id] = r.failures[id] + 1
			incomplete = errors.Join(incomplete, fmt.Errorf("PR #%d: %w", pr.Number, err))
			continue
		}
		r.settled[id] = true
		if watch == nil {
			continue
		}
		issue := watch.Issue
		slots := run.claims
		slots.mu.Lock()
		_, claimed := slots.issues[issue.Number]
		if ctx.Err() != nil || slots.idle || claimed {
			slots.mu.Unlock()
			watch.Monitor.Finish(readypr.Canceled)
			continue
		}
		owner := slots.reserve(issue.Number, 0, issue.ReopenCount, issue.PublicApprovalRequired, id)
		slots.mu.Unlock()
		run.watchers.add(owner, id, watch.Monitor)
	}
	r.failures = failures
	return errors.Join(incomplete, ctx.Err())
}
