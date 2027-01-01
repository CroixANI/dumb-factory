package delivery

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func (p *PreparedResume) mergeMonitor(result ResumeResult, logger *slog.Logger, writes prWrites) *mergeMonitor {
	d := p.d
	b := p.auth.binding()
	*p.state = prRepairState{repairs: p.state.repairs, expectedHead: result.Target.Head}
	repair := *d.repair
	repair.tele = nil
	repair.attributed = true
	repair.issueNumber = b.issue
	repair.logger = logger
	writes.snapshot = reportSnapshot(repair.snapshot, p.state, p.listedMergeHead)
	repair.report = newConflictReporter(logger, writes)

	checkIdentity := func(snap github.PRSnapshot) error {
		if !snap.URLVerified || snap.Number != p.auth.target.PR || !matchesIdlePR(d.cfg.Repo, snap.Number, snap.URL) {
			return errors.New("resumed PR identity could not be verified")
		}
		return nil
	}

	return &mergeMonitor{
		mergeObserver: mergeObserver{
			repo: d.cfg.Repo, prURL: b.url, branch: b.branch, poll: d.worker.poll, minRetry: d.worker.minRetry,
			state: p.state, snapshot: repair.snapshot, validateSnapshot: checkIdentity,
			updates: repair.updates, updatable: func(snap github.PRSnapshot) bool {
				_, eligible := readyRepairLabels(snap)
				return eligible
			},
			claimed: p.verifyMergeClaim,
		},
		logger: logger, branchHead: fetchBranchHead,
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
						traceFrom(ctx).observeMerge(fresh)
						return conflictAction{stop: true, outcome: monitorMerged}
					case fresh.IsClosed():
						return conflictAction{stop: true, outcome: monitorClosed}
					}
				}
				logger.Warn("resumed PR no longer has the verified issue claim")
				return conflictAction{stop: true, outcome: monitorEscalated}
			case err != nil:
				logger.Warn("resumed PR claim check inconclusive; retrying merge status")
				return conflictAction{}
			}
			action, err := repair.repair(ctx, snap, p.state)
			if err != nil && ctx.Err() == nil {
				logger.Warn("resumed PR conflict repair deferred", "err", err)
			}
			if !action.stop && ctx.Err() == nil {
				traceFrom(ctx).stage(store.StageWaitingMerge)
			}
			return action
		},
		report: func(ctx context.Context, snap github.PRSnapshot, _ string, reason escalationReason) bool {
			labels, eligible := readyRepairLabels(snap)
			if !eligible || !snap.Conflicting() || AutomationHeld(snap) || !p.matchesMergeSource(snap) {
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

func (p *PreparedResume) claimSnapshot(ctx context.Context, repo, url string) (github.PRSnapshot, error) {
	snap, err := p.d.repair.snapshot(ctx, repo, url)
	if err == nil {
		err = p.verifyMergeClaim(ctx, snap)
	}
	return snap, err
}

func (p *PreparedResume) verifyMergeClaim(ctx context.Context, snap github.PRSnapshot) error {
	if !p.matchesMergeSource(snap) {
		return github.ErrUnverifiedClaim
	}
	return verifyRepairClaim(ctx, p.auth.gh.VerifyPRIssueClaim, p.auth.target.Repo, p.auth.binding().issue, snap)
}

func (p *PreparedResume) listedMergeHead(ctx context.Context, snap github.PRSnapshot) (string, error) {
	if !p.matchesMergeSource(snap) {
		return "", github.ErrUnverifiedClaim
	}
	return listedClaimHead(ctx, p.auth.gh.VerifyListedPRIssueClaim, p.auth.target.Repo, p.auth.binding().issue, snap)
}

type claimReader func(context.Context, string, int, string) (github.PRIssueClaim, error)

type listedClaimReader func(context.Context, string, int) (github.PRIssueClaim, error)

func verifyRepairClaim(ctx context.Context, read claimReader, repo string, issue int, snap github.PRSnapshot) error {
	claimed, err := claimedIssue(ctx, read, repo, snap)
	if err == nil && claimed != issue {
		err = github.ErrUnverifiedClaim
	}
	return err
}

func claimedIssue(ctx context.Context, read claimReader, repo string, snap github.PRSnapshot) (int, error) {
	claim, err := read(ctx, repo, snap.Number, snap.HeadSHA)
	if err != nil {
		return 0, err
	}
	if !claimNamesPR(claim, repo, snap) || !strings.EqualFold(claim.HeadSHA, snap.HeadSHA) {
		return 0, github.ErrUnverifiedClaim
	}
	return claim.IssueNumber, ctx.Err()
}

func listedClaimHead(ctx context.Context, read listedClaimReader, repo string, issue int, snap github.PRSnapshot) (string, error) {
	claim, err := read(ctx, repo, snap.Number)
	if err != nil {
		return "", err
	}
	if !claimNamesPR(claim, repo, snap) || claim.IssueNumber != issue {
		return "", github.ErrUnverifiedClaim
	}
	return claim.HeadSHA, ctx.Err()
}

func claimNamesPR(claim github.PRIssueClaim, repo string, snap github.PRSnapshot) bool {
	return claim.IssueNumber > 0 && claim.HeadRef == snap.HeadRefName && claim.PRNumber == snap.Number &&
		strings.EqualFold(claim.Repo, repo) && matchesIdlePR(repo, snap.Number, claim.PRURL)
}
