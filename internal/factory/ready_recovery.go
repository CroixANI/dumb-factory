package factory

import (
	"context"
	"errors"
	"fmt"

	"dumb-factory/internal/readypr"
)

func (p *Pool) recoverMonitors(ctx context.Context, run *poolRun, recovered map[readypr.Identity]bool) error {
	prs, err := p.FetchClaims(ctx)
	if err != nil {
		run.claims.claimsFailed()
		return err
	}
	if run.claims.freeSlots.report != nil {
		run.claims.recordCapacity(newPRCapacity(p.openIssuePRLimit(), prs))
	}
	var incomplete error
	for _, pr := range prs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id := readypr.Identify(pr.Repo, pr.Number)
		if recovered[id] {
			continue
		}
		watch, err := p.RecoverReady(ctx, pr)
		if err != nil {
			incomplete = errors.Join(incomplete, fmt.Errorf("PR #%d: %w", pr.Number, err))
			continue
		}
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
		recovered[id] = true
	}
	return errors.Join(incomplete, ctx.Err())
}
