package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

type ResumeResult struct {
	Target       ResumeTarget
	PRURL        string
	Branch       string
	Issue        int
	Action       ResumeAction
	Round        int
	LastStep     ResumeStepResult
	previousHead string
}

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

	rec, err := a.records.Load(a.target.PR)
	switch {
	case err != nil && !errors.Is(err, store.ErrReviewRecordMissing):
		return result, a.final(ctx, resumeRefuse(ResumeRefusedRecord, "%s", recordLoadProblem(err)))
	case hasResumePromotionJournal(rec):
		result.Action, result.Round = ResumeActionPromote, rec.Round
		traceFrom(ctx).stage(store.StagePublishingPR)
		return result, a.promoteResumed(ctx, rec)
	}

	az, err := authorizeBeforeFirstTurn(ctx, a)
	if err != nil {
		return result, err
	}
	traceFrom(ctx).resumeIdentity(a.binding())
	if err := checkResumeBudget(az.Decision); err != nil {
		return result, err
	}
	if pendingResumePush(az) {
		traceFrom(ctx).recordChangeSize(ctx, step.RepoRoot, az.Decision.HeadSHA)
	}
	if az.Record.Verdict != nil {
		traceFrom(ctx).recordedRound(az.Record, az.commentLinks)
	}
	push := step.preservedFixPush()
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
		if az.Decision.Action == ResumeActionHandoff {
			traceFrom(ctx).stage(store.StagePublishingPR)
			return result, a.handoffSuggestions(ctx, az)
		}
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
			result.previousHead = az.Record.HeadSHA
			a = a.atFixHead(az.Decision.HeadSHA)
			result.Target = a.target
		}
		result.Action, result.Round = az.Decision.Action, az.Decision.Round
		if shutdown.SchedulingStopped(ctx) {
			return result, stopBeforeResumedTurn(step, az.Decision)
		}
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

func authorizeBeforeFirstTurn(ctx context.Context, a *ResumeEvidenceAuthorizer) (ResumeAuthorization, error) {
	wait, end := shutdown.WaitContext(ctx)
	defer end()
	az, err := a.Authorize(wait)
	if err != nil && ctx.Err() == nil && shutdown.SchedulingStopped(ctx) {
		return az, fmt.Errorf("resume stopped before its first step: %w", shutdown.ErrStopped)
	}
	return az, err
}

func stopBeforeResumedTurn(step *ResumeStep, d ResumeDecision) error {
	logger := step.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("resume delivered its result during shutdown; run resume --pr to continue",
		"next_action", d.Action, "round", d.Round, "head_sha", d.HeadSHA)
	return fmt.Errorf("resume stopped before the %s of round %d: %w", d.Action, d.Round, shutdown.ErrStopped)
}

func checkResumeBudget(d ResumeDecision) error {
	if d.Round > d.MaxRounds {
		return resumeRefuse(ResumeRefusedRounds, "round %d exceeds the effective resume budget of %d", d.Round, d.MaxRounds)
	}
	return nil
}

func pendingResumePush(az ResumeAuthorization) bool {
	return slices.ContainsFunc(az.Record.Effects, func(e store.ReviewEffect) bool {
		return e.Kind == store.ReviewEffectPush && e.Target == az.Decision.HeadSHA && e.State == store.ReviewEffectPending
	})
}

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
