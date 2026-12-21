package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

// PreparedResume binds a read-only preflight to the exact issue and PR the
// scheduler may claim. The worker reauthorizes against this same binding.
type PreparedResume struct {
	d        *Delivery
	auth     *ResumeEvidenceAuthorizer
	state    *prRepairState
	Decision ResumeDecision
	Issue    github.Issue
	PRURL    string
}

// ResumeWatched checks the same PR registry used by workers, archive merge
// watches and idle conflict reconciliation. It performs no remote reads.
func (d *Delivery) ResumeWatched(target ResumeTarget) bool {
	return d.registry.watched(fmt.Sprintf("https://github.com/%s/pull/%d", target.Repo, target.PR))
}

// PrepareResume reads GitHub and the repository's private review record
// without writing or starting a harness. It must precede local admission.
func (d *Delivery) PrepareResume(ctx context.Context, target ResumeTarget) (*PreparedResume, error) {
	return d.prepareResume(ctx, github.NewClient(nil), target)
}

func (d *Delivery) prepareResume(ctx context.Context, gh *github.Client, target ResumeTarget) (*PreparedResume, error) {
	if !reviewEnabled(d.cfg) {
		return nil, resumeRefuse(ResumeRefusedReviewer, "no reviewer is configured")
	}
	if d.worker.records == nil {
		return nil, resumeRefuse(ResumeRefusedRecord, "the review record store is unavailable")
	}
	a, err := NewResumeEvidenceAuthorizer(d.cfg, gh, d.worker.records, target)
	if err != nil {
		return nil, err
	}
	decision, err := a.preflight(ctx)
	if err != nil {
		return nil, err
	}
	b := a.binding()
	owner, repo, _ := strings.Cut(target.Repo, "/")
	reopens, open, err := gh.DispatchState(ctx, owner, repo, b.issue)
	if err != nil {
		return nil, a.classify(ctx, "the current issue state", err)
	}
	if !open {
		return nil, resumeRefuse(ResumeRefusedClaim, "the issue of the claim is no longer open")
	}
	return &PreparedResume{
		d: d, auth: a, Decision: decision, PRURL: b.url,
		Issue: github.Issue{Number: b.issue, ReopenCount: reopens},
	}, nil
}

// preflight follows the same routing as runResume. A journal may describe
// a verified Ready transition or a removed technical hold, so the ordinary
// Draft decision alone cannot admit it.
func (a *ResumeEvidenceAuthorizer) preflight(ctx context.Context) (ResumeDecision, error) {
	if !reviewEnabled(a.cfg) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedReviewer, "no reviewer is configured")
	}
	rec, err := a.records.Load(a.target.PR)
	if err != nil && !errors.Is(err, store.ErrReviewRecordMissing) {
		return ResumeDecision{}, a.final(ctx, resumeRefuse(ResumeRefusedRecord, "%s", recordLoadProblem(err)))
	}
	if !hasResumePromotionJournal(rec) {
		az, err := a.authorize(ctx, false, a.records.Load)
		if err != nil {
			return ResumeDecision{}, err
		}
		if pendingResumeComment(az) {
			az.Decision.Action = ResumeActionPublishReview
		}
		if az.Decision.Action != ResumeActionPromote {
			return az.Decision, nil
		}
		rec = az.Record
	}

	gh, ok := a.gh.(promotionEvidenceReader)
	if !ok {
		return ResumeDecision{}, unsupported("the GitHub client cannot verify the promotion timeline")
	}
	decision := ResumeDecision{Action: ResumeActionPromote, HeadSHA: a.target.Head}
	if rec.ResumeHandoff != nil {
		legacy := rec.ResumeHandoff.LegacyFix != nil
		proof, err := a.readHeldPromotion(ctx, a.records.Load, gh.FetchPRPromotionClosingEvidence, legacy)
		decision.Round = proof.record.Round
		return decision, err
	}
	snap, err := a.readUnheldPromotion(ctx, a.records.Load, gh.FetchPRPromotionClosingEvidence)
	decision.Round = snap.record.Round
	return decision, err
}

// Reserve claims the actual PR in delivery's shared registry. The scheduler
// calls it under its slot lock after checking issue and slot availability.
func (p *PreparedResume) Reserve() bool {
	if p.state != nil {
		return false
	}
	p.state = p.d.registry.acquire(p.PRURL)
	return p.state != nil
}

// Release returns the reserved PR to the shared registry after the worker
// and any merge monitoring have stopped.
func (p *PreparedResume) Release() {
	if p.state != nil {
		p.d.registry.release(p.PRURL)
		p.state = nil
	}
}

// Run continues the prepared request through Ready using the ordinary resume
// executor. The scheduler holds the issue, slot and PR for the entire call.
func (p *PreparedResume) Run(ctx context.Context, slot int) (ResumeResult, error) {
	return runResume(ctx, p.auth, p.d.worker.resumeStep(p.d.logger.With("slot", slot, "issue", p.Issue.Number)))
}

// WaitMerge uses the normal monitor and published repair path after Ready.
// Resume has already released its temporary branch checkout. A later
// conflict can therefore use a fresh worktree, as idle repair does.
func (p *PreparedResume) WaitMerge(ctx context.Context, slot int, result ResumeResult) Result {
	d := p.d
	b := p.auth.binding()
	logger := d.logger.With("slot", slot, "issue", b.issue)
	// Ready verified this exact factory head. Keep the existing repair budget.
	*p.state = prRepairState{repairs: p.state.repairs, expectedHead: result.Target.Head}
	repair := *d.repair
	repair.attributed = true
	repair.report = newConflictReporter(logger, hostPRWrites)
	repair.issueNumber = b.issue
	monitor := &mergeMonitor{
		repo: d.cfg.Repo, prURL: b.url, branch: b.branch, poll: d.poll, logger: logger,
		state: p.state, snapshot: repair.snapshot, branchHead: fetchBranchHead,
		validateSnapshot: func(snap github.PRSnapshot) error {
			if !snap.URLVerified {
				return errors.New("resumed PR identity could not be verified")
			}
			return nil
		},
		onConflict: func(ctx context.Context, snap github.PRSnapshot) conflictAction {
			if _, eligible := readyRepairLabels(snap); !eligible {
				return conflictAction{}
			}
			claim, err := p.auth.gh.VerifyPRIssueClaim(ctx, d.cfg.Repo, snap.Number, snap.HeadSHA)
			if err != nil || claim.IssueNumber != b.issue || claim.HeadRef != b.branch {
				if ctx.Err() == nil {
					logger.Warn("resumed PR claim could not be verified for conflict repair")
				}
				return conflictAction{stop: true, outcome: monitorEscalated}
			}
			action, err := repair.repair(ctx, snap, p.state)
			if err != nil && ctx.Err() == nil {
				logger.Warn("resumed PR conflict repair deferred")
			}
			return action
		},
	}
	return issueMonitorResult(monitor.run(ctx))
}
