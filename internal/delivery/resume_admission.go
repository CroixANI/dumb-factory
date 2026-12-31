package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/repoid"
	"dumb-factory/internal/store"
)

type PreparedResume struct {
	d        *Delivery
	auth     *ResumeEvidenceAuthorizer
	state    *prRepairState
	Decision ResumeDecision
	Issue    github.Issue
	PRURL    string
}

func (d *Delivery) ResumeWatched(target ResumeTarget) bool {
	return d.registry.watched(fmt.Sprintf("https://github.com/%s/pull/%d", target.Repo, target.PR))
}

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
	owner, repo, _ := repoid.Split(target.Repo)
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

func (p *PreparedResume) Reserve() bool {
	if p.state != nil {
		return false
	}
	p.state = p.d.registry.acquire(p.PRURL)
	return p.state != nil
}

func (p *PreparedResume) Release() {
	if p.state != nil {
		p.d.registry.release(p.PRURL)
		p.state = nil
	}
}

func (p *PreparedResume) RunContinuous(ctx context.Context, slot int, req store.ResumeRequest, replyLost bool) Result {
	logger := p.d.logger.With("slot", slot, "issue", p.Issue.Number)
	return p.runContinuous(ctx, slot, req, replyLost, p.d.worker.resumeStep(logger), logger)
}

func (p *PreparedResume) runContinuous(ctx context.Context, slot int, req store.ResumeRequest, replyLost bool, step *ResumeStep, logger *slog.Logger) Result {
	tr, event := p.d.worker.tele.beginResume(req, p, slot, replyLost)
	ctx = withTrace(ctx, tr)
	result, err := runResume(ctx, p.auth, step)
	reason := resumeOutcomeReason(ctx, result, err)
	tr.resumeOutcome(event, result, reason, true)
	ended := []any{"request_id", req.ID, "pr", req.PR, "head", result.Target.Head,
		"step", result.Action, "round", result.Round, "reason", reason}
	if err != nil {
		ended = append(ended, "detail", ResumeFailureDetail(err))
	}
	logger.Info("resume review ended", ended...)
	if err != nil {
		if h := readypr.FromContext(ctx); h != nil && h.Quarantine != nil && result.LastStep.Retained != nil {
			h.Quarantine(result.LastStep.Retained)
			return ResultFailed
		}
		if ctx.Err() != nil {
			return ResultCanceled
		}
		return ResultEscalated
	}

	if transferred, done := p.transferReady(ctx, result); done {
		if transferred == ResultTransferred {
			p.state = nil
		} else {
			tr.finishIssue(transferred)
		}
		return transferred
	}
	endWait := tr.waitMerge()
	outcome := p.mergeMonitor(result, logger, hostPRWrites()).run(ctx)
	endWait(outcome.String())
	terminal := issueMonitorResult(outcome)
	tr.finishIssue(terminal)
	return terminal
}

func (p *PreparedResume) transferReady(ctx context.Context, result ResumeResult) (Result, bool) {
	w := p.d.worker
	if h := readypr.FromContext(ctx); h == nil || h.Accept == nil || w.repairReady == nil {
		return 0, false
	}
	previous := p.state.expectedHead
	if result.previousHead != "" {
		previous = result.previousHead
	}
	p.state.recordPush(previous, result.Target.Head)
	traceFrom(ctx).milestone(store.MilestoneHeadChanged, result.PRURL, result.Target.Head)
	pr := publishedPR{repo: result.Target.Repo, url: result.PRURL, branch: result.Branch}
	return w.transferReady(ctx, result.Issue, pr, p.state, true, p.claimSnapshot, func() error { return nil })
}
