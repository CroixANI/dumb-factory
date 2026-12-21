package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
		if err := checkResumeBudget(az.Decision); err != nil {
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

// RunContinuous records one admitted attempt from the initial resume step
// through the end of merge monitoring. The scheduler owns its reservations.
func (p *PreparedResume) RunContinuous(ctx context.Context, slot int, req store.ResumeRequest, replyLost bool) Result {
	logger := p.d.logger.With("slot", slot, "issue", p.Issue.Number)
	return p.runContinuous(ctx, slot, req, replyLost, p.d.worker.resumeStep(logger), logger)
}

func (p *PreparedResume) runContinuous(ctx context.Context, slot int, req store.ResumeRequest, replyLost bool, step *ResumeStep, logger *slog.Logger) Result {
	tr, event := p.d.worker.tele.beginResume(req, p, slot, replyLost)
	ctx = withTrace(ctx, tr)
	result, err := runResume(ctx, p.auth, step)
	reason := ResumeFailureReason(err)
	switch {
	case err != nil && ctx.Err() != nil:
		reason = "canceled"
	case reason == "operational-failure" && result.LastStep.Reason != "":
		reason = string(result.LastStep.Reason)
	}
	tr.resumeOutcome(event, result, reason)
	logger.Info("resume review ended", "request_id", req.ID, "pr", req.PR, "head", result.Target.Head,
		"step", result.Action, "round", result.Round, "reason", reason)
	if err != nil {
		if ctx.Err() != nil {
			return ResultCanceled
		}
		// The open PR keeps its issue claimed after a failed continuation.
		return ResultEscalated
	}

	endWait := tr.waitMerge()
	outcome := p.mergeMonitor(result, logger, hostPRWrites).run(ctx)
	endWait(outcome.String())
	terminal := issueMonitorResult(outcome)
	tr.finishIssue(terminal)
	return terminal
}
