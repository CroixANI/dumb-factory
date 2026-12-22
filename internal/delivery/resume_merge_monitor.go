package delivery

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

// mergeMonitor uses a fresh worktree for conflicts because resume has already
// released its temporary branch checkout.
func (p *PreparedResume) mergeMonitor(result ResumeResult, logger *slog.Logger, writes prWrites) *mergeMonitor {
	d := p.d
	b := p.auth.binding()
	// Verified Ready establishes the factory head. Keep the existing budget.
	*p.state = prRepairState{repairs: p.state.repairs, expectedHead: result.Target.Head}
	repair := *d.repair
	// This repair belongs to the resumed slot even if its trace was unavailable.
	repair.tele = nil
	repair.attributed = true
	repair.issueNumber = b.issue
	repair.logger = logger
	writes.snapshot = func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
		snap, err := repair.snapshot(ctx, repo, url)
		if err == nil {
			err = p.verifyMergeClaim(ctx, snap)
		}
		return snap, err
	}
	repair.report = newConflictReporter(logger, writes)

	checkIdentity := func(snap github.PRSnapshot) error {
		if !snap.URLVerified || snap.Number != p.auth.target.PR || !matchesIdlePR(d.cfg.Repo, snap.Number, snap.URL) {
			return errors.New("resumed PR identity could not be verified")
		}
		return nil
	}

	return &mergeMonitor{
		repo: d.cfg.Repo, prURL: b.url, branch: b.branch, poll: d.poll, logger: logger,
		state: p.state, snapshot: repair.snapshot, branchHead: fetchBranchHead,
		validateSnapshot: checkIdentity,
		onCI: func(ctx context.Context, s github.PRSnapshot, state *prRepairState) (conflictAction, error) {
			if _, ok := readyRepairLabels(s); !ok {
				return conflictAction{}, nil
			}
			if err := p.verifyMergeClaim(ctx, s); err != nil {
				return conflictAction{}, err
			}
			return repair.checkCI(ctx, s, state)
		},
		onConflict: func(ctx context.Context, snap github.PRSnapshot) conflictAction {
			if _, eligible := readyRepairLabels(snap); !eligible {
				return conflictAction{}
			}
			err := p.verifyMergeClaim(ctx, snap)
			if ctx.Err() != nil {
				return conflictAction{stop: true, outcome: monitorCanceled}
			}
			if outcome, terminal := endedPR(err); terminal {
				return conflictAction{stop: true, outcome: outcome}
			}
			switch {
			case errors.Is(err, github.ErrUnverifiedClaim):
				// The claim lookup can lose the open issue after seeing the
				// PR in the open listing. Check for a merge or close before
				// deciding that this is an ownership loss.
				fresh, readErr := repair.snapshot(ctx, d.cfg.Repo, b.url)
				if ctx.Err() != nil {
					return conflictAction{stop: true, outcome: monitorCanceled}
				}
				if readErr != nil {
					return conflictAction{}
				}
				if checkIdentity(fresh) == nil {
					switch {
					case fresh.IsMerged():
						return conflictAction{stop: true, outcome: monitorMerged}
					case fresh.IsClosed():
						return conflictAction{stop: true, outcome: monitorClosed}
					}
				}
				logger.Warn("resumed PR no longer has the verified issue claim")
				return conflictAction{stop: true, outcome: monitorEscalated}
			case err != nil:
				// A missing PR in the open listing can mean merge or close.
				// The next snapshot checks the actual terminal state.
				logger.Warn("resumed PR claim check inconclusive; retrying merge status")
				return conflictAction{}
			}
			action, err := repair.repair(ctx, snap, p.state)
			if err != nil && ctx.Err() == nil {
				logger.Warn("resumed PR conflict repair deferred")
			}
			if !action.stop && ctx.Err() == nil {
				traceFrom(ctx).stage(store.StageWaitingMerge)
			}
			return action
		},
		report: func(ctx context.Context, snap github.PRSnapshot, _ string, reason escalationReason) bool {
			labels, eligible := readyRepairLabels(snap)
			if !eligible || !snap.Conflicting() || automationHeld(snap) || !p.matchesMergeSource(snap) {
				return false
			}
			pr := publishedPR{repo: d.cfg.Repo, url: b.url, branch: b.branch, recoveredLabels: labels}
			check := pr.escalationCheck(func(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
				fresh, err := writes.snapshot(ctx, repo, url)
				if err == nil && !fresh.Conflicting() {
					err = errPRWriteBlocked
				}
				return fresh, err
			}, snap.HeadSHA, false)
			return writes.escalate(ctx, logger, pr.repo, pr.url, reason, check)
		},
	}
}

func (p *PreparedResume) matchesMergeSource(snap github.PRSnapshot) bool {
	return matchesLivePRSource(p.auth.target.Repo, p.auth.target.PR, p.auth.binding().branch, snap) && snap.BaseRefName == "main"
}

func (p *PreparedResume) verifyMergeClaim(ctx context.Context, snap github.PRSnapshot) error {
	if !p.matchesMergeSource(snap) {
		return github.ErrUnverifiedClaim
	}
	b := p.auth.binding()
	claim, err := p.auth.gh.VerifyPRIssueClaim(ctx, p.auth.target.Repo, snap.Number, snap.HeadSHA)
	if err != nil {
		return err
	}
	if claim.IssueNumber != b.issue || claim.HeadRef != b.branch || claim.PRNumber != snap.Number ||
		!strings.EqualFold(claim.Repo, p.auth.target.Repo) || !matchesIdlePR(p.auth.target.Repo, snap.Number, claim.PRURL) ||
		!strings.EqualFold(claim.HeadSHA, snap.HeadSHA) {
		return github.ErrUnverifiedClaim
	}
	return ctx.Err()
}
