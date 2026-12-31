package factory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

const maxRecoveryReads = 5

type readyRecovery struct {
	listed  bool
	started bool
	unread  map[readypr.Identity]int
	held    map[readypr.Identity]bool
	next    time.Time
}

func (r *readyRecovery) pending() bool {
	return r != nil && (!r.listed || len(r.unread)+len(r.held) != 0)
}

func (r *readyRecovery) blocksDispatch() bool {
	if r == nil || !r.listed {
		return r != nil
	}
	for _, failures := range r.unread {
		if failures < maxRecoveryReads {
			return true
		}
	}
	return false
}

func (r *readyRecovery) due(prs []github.OpenPRClaim, claimed map[int]bool) []github.OpenPRClaim {
	unread, held := make(map[readypr.Identity]int), make(map[readypr.Identity]bool)
	var due []github.OpenPRClaim
	for _, pr := range prs {
		id := readypr.Identify(pr.Repo, pr.Number)
		failures, known := r.unread[id]
		known = known || r.held[id] || !r.listed
		switch {
		case slices.ContainsFunc(pr.Issues, func(issue int) bool { return claimed[issue] }):
			if known {
				held[id] = true
			}
		case pr.Held:
			held[id] = true
		case known:
			unread[id] = failures
			due = append(due, pr)
		}
	}
	r.listed, r.unread, r.held = true, unread, held
	return due
}

func (p *Pool) recoverReady(ctx context.Context, run *poolRun, logger *slog.Logger, now func() time.Time) {
	prs, err := p.FetchClaims(ctx)
	defer func() { run.recovery.next = now().Add(p.Poll) }()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		run.claims.claimsFailed()
		p.logFetchFailure(logger, "Ready PR recovery incomplete", err)
		return
	}
	if run.claims.freeSlots.report != nil {
		run.claims.recordCapacity(newPRCapacity(p.openIssuePRLimit(), prs))
	}
	p.watchReady(ctx, run, prs, logger, now())
}

func (p *Pool) watchReady(ctx context.Context, run *poolRun, prs []github.OpenPRClaim, logger *slog.Logger, now time.Time) {
	r := run.recovery
	blocked := r.blocksDispatch()
	var incomplete error
	for _, pr := range r.due(prs, run.claims.excluded()) {
		if ctx.Err() != nil {
			return
		}
		id := readypr.Identify(pr.Repo, pr.Number)
		recovered, err := p.RecoverReady(ctx, pr)
		switch {
		case errors.Is(err, readypr.ErrHeld):
			delete(r.unread, id)
			r.held[id] = true
			continue
		case err != nil:
			r.unread[id]++
			incomplete = errors.Join(incomplete, fmt.Errorf("PR #%d: %w", pr.Number, err))
			continue
		}
		delete(r.unread, id)
		if recovered == nil {
			continue
		}
		owner, ok := run.claims.reservePending(ctx, recovered.Issue, id)
		if !ok {
			recovered.Monitor.Finish(readypr.Canceled)
			r.held[id] = true
			continue
		}
		run.watchers.add(owner, id, recovered.Monitor)
	}
	r.next = now.Add(p.Poll)
	if incomplete == nil || ctx.Err() != nil {
		return
	}
	p.logFetchFailure(logger, "Ready PR recovery incomplete", incomplete)
	if blocked && !r.blocksDispatch() {
		logger.Warn("dispatch continues without the Ready PRs that cannot be read; reading them again in the background",
			"prs", len(r.unread), "attempts", maxRecoveryReads)
	}
}
