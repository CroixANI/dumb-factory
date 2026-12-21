package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

// ResumeResult reports the last bound target and, when a harness step ran,
// its local diagnostics (including any retained work). A nil error from
// RunResume means Ready was verified and the completed record was retired.
type ResumeResult struct {
	Target ResumeTarget
	PRURL  string
	Branch string
	Issue  int
	// Action and Round identify the last decision attempted, including host
	// steps that have no LastStep result.
	Action   ResumeAction
	Round    int
	LastStep ResumeStepResult
}

// RunResume continues one explicitly admitted PR through Ready. The caller
// holds repository ownership and reserves the issue and PR against other
// workers for the entire call. It uses the same quota policy as RunIssue.
func (d *Delivery) RunResume(ctx context.Context, slot int, target ResumeTarget) (ResumeResult, error) {
	if !reviewEnabled(d.cfg) {
		return ResumeResult{Target: target}, resumeRefuse(ResumeRefusedReviewer, "no reviewer is configured")
	}
	a, err := NewResumeEvidenceAuthorizer(d.cfg, github.NewClient(nil), d.worker.records, target)
	if err != nil {
		return ResumeResult{Target: target}, err
	}
	return d.runForegroundResume(ctx, slot, a, d.worker.resumeStep(d.logger.With("slot", slot)))
}

func (d *Delivery) runForegroundResume(ctx context.Context, slot int, a *ResumeEvidenceAuthorizer, step *ResumeStep) (ResumeResult, error) {
	target := a.target
	tr := d.worker.tele.begin(store.BlueprintIssue, store.RunSummary{
		Kind: store.KindResume, Slot: slot,
		PRURL: fmt.Sprintf("https://github.com/%s/pull/%d", target.Repo, target.PR),
	})
	result, err := runResume(withTrace(ctx, tr), a, step)
	tr.resumeOutcome(store.ResumeEvent{PR: target.PR}, result, resumeOutcomeReason(ctx, result, err), false)
	return result, err
}

func runResume(ctx context.Context, a *ResumeEvidenceAuthorizer, step *ResumeStep) (result ResumeResult, err error) {
	result.Target = a.target
	defer func() {
		if b := a.binding(); b != nil {
			result.PRURL, result.Branch, result.Issue = b.url, b.branch, b.issue
			traceFrom(ctx).resumeIdentity(b)
		}
	}()
	if err := ctx.Err(); err != nil {
		return result, err
	}

	// A promotion journal can outlive the label or the Draft. Select its
	// reconciler before ordinary authorization, which rightly refuses those
	// states. This load only routes the request. Promotion reads and proves
	// the current record and GitHub state again before acting.
	rec, err := a.records.Load(a.target.PR)
	switch {
	case err != nil && !errors.Is(err, store.ErrReviewRecordMissing):
		return result, a.final(ctx, resumeRefuse(ResumeRefusedRecord, "%s", recordLoadProblem(err)))
	case hasResumePromotionJournal(rec):
		result.Action, result.Round = ResumeActionPromote, rec.Round
		traceFrom(ctx).stage(store.StagePublishingPR)
		return result, a.promoteResumed(ctx, rec)
	}

	az, err := a.Authorize(ctx)
	if err != nil {
		return result, err
	}
	traceFrom(ctx).resumeIdentity(a.binding())
	if err := checkResumeBudget(az.Decision); err != nil {
		return result, err
	}
	push := ResumeFixPush{Worktrees: step.Worktrees, Git: step.Git}
	// At most one review, publication, fix and push per remaining round.
	// Ready is terminal and its executor handles its own journal transitions.
	for remaining := 4 * (az.Decision.MaxRounds - az.Decision.Round + 1); remaining > 0; remaining-- {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		result.Action, result.Round = az.Decision.Action, az.Decision.Round
		if az.Decision.Action == ResumeActionPublishReview || pendingResumeComment(az) {
			result.Action = ResumeActionPublishReview
			traceFrom(ctx).stage(store.StagePublishingPR)
			az, err = a.PublishReview(ctx, az)
			if err != nil {
				return result, err
			}
		}
		result.Action, result.Round = az.Decision.Action, az.Decision.Round
		if az.Decision.Action == ResumeActionPromote {
			traceFrom(ctx).stage(store.StagePublishingPR)
			return result, a.promoteResumed(ctx, az.Record)
		}
		if az.Decision.Action == ResumeActionPushFix || az.Decision.Action == ResumeActionReview && az.Record.PreservedFixRef != "" {
			result.Action = ResumeActionPushFix
			az, err = push.Run(ctx, a, az)
			if err != nil {
				return result, err
			}
			// Run has confirmed this exact preserved fix on GitHub and origin
			// and saved its confirmation. Keep the same identity binding.
			a = a.atFixHead(az.Decision.HeadSHA)
			result.Target = a.target
		}
		result.Action, result.Round = az.Decision.Action, az.Decision.Round
		next, local, err := runResumeLocal(ctx, a, step, az)
		if local.Outcome != "" {
			result.LastStep = local
		}
		if err != nil {
			return result, err
		}
		az = next
	}
	return result, resumeRefuse(ResumeRefusedRounds, "the admitted resume reached its step limit")
}

func runResumeLocal(ctx context.Context, a *ResumeEvidenceAuthorizer, step *ResumeStep, az ResumeAuthorization) (ResumeAuthorization, ResumeStepResult, error) {
	checkpoint, err := a.RecordCheckpoint(az)
	if err != nil {
		return ResumeAuthorization{}, ResumeStepResult{}, err
	}
	in, err := a.StepInput(az, checkpoint)
	if err != nil {
		return ResumeAuthorization{}, ResumeStepResult{}, err
	}
	switch az.Decision.Action {
	case ResumeActionFix:
		traceFrom(ctx).stage(store.StageFixing)
	case ResumeActionReview:
		traceFrom(ctx).stage(store.StageReviewing)
	}
	ctx = context.WithValue(ctx, launchIssueKey{}, az.Issue)
	local := step.Run(withRound(ctx, az.Decision.Round), in)
	if local.Outcome != ResumeStepDone {
		return ResumeAuthorization{}, local, fmt.Errorf("resume %s %s (%s): %w", local.Action, local.Outcome, local.Reason, local.Err)
	}
	next, err := a.Authorize(ctx)
	if err != nil {
		return ResumeAuthorization{}, local, err
	}
	if err := checkpoint.checkRecord(next.Record); err != nil {
		return ResumeAuthorization{}, local, err
	}
	switch {
	case local.Action == ResumeActionFix && next.Decision.Action == ResumeActionPushFix && next.Decision.FixSHA == local.FixSHA:
	case local.Action == ResumeActionReview && next.Decision.Action == ResumeActionPublishReview:
	default:
		return ResumeAuthorization{}, local, ErrResumeRecordChanged
	}
	if next.Decision.Round != az.Decision.Round || next.Decision.MaxRounds != az.Decision.MaxRounds ||
		next.Decision.RecordedMax != az.Decision.RecordedMax || !sameResumeHandoff(next.Decision.Handoff, az.Decision.Handoff) {
		return ResumeAuthorization{}, local, ErrResumeRecordChanged
	}
	return next, local, nil
}

// checkResumeBudget covers steps that use an existing round, including
// publishing or confirming an approval without starting another review.
func checkResumeBudget(d ResumeDecision) error {
	if d.Round > d.MaxRounds {
		return resumeRefuse(ResumeRefusedRounds, "round %d exceeds the effective resume budget of %d", d.Round, d.MaxRounds)
	}
	return nil
}

// A Fix or Promote decision can identify a matching remote comment while
// its intent is still pending. Confirm it durably before any downstream step.
func pendingResumeComment(az ResumeAuthorization) bool {
	rec, d := az.Record, az.Decision
	if rec.Phase != store.ReviewPhaseVerdict || d.reviewCommentID == "" {
		return false
	}
	key, err := (ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}).Key()
	return err == nil && slices.ContainsFunc(rec.Effects, func(e store.ReviewEffect) bool {
		return e.Key == key && e.State == store.ReviewEffectPending
	})
}

func (a *ResumeEvidenceAuthorizer) promoteResumed(ctx context.Context, rec store.ReviewRecord) error {
	if rec.ResumeHandoff != nil {
		if rec.ResumeHandoff.LegacyFix != nil {
			return a.PromoteLegacy(ctx)
		}
		return a.PromoteRecordedHandoff(ctx)
	}
	return a.PromoteUnheld(ctx)
}

func hasResumePromotionJournal(rec store.ReviewRecord) bool {
	return rec.LegacyPromotion != nil || rec.UnheldReadyAt != nil
}
