package delivery

import (
	"context"
	"log/slog"

	"dumb-factory/internal/shutdown"
)

func drained(ctx context.Context) bool {
	return shutdown.SchedulingStopped(ctx) && ctx.Err() == nil
}

func (l *reviewLoop) leaveRepairForResume(logger *slog.Logger, head string) conflictAction {
	unsaved := conflictAction{stop: true, outcome: monitorEscalated, escalate: repairReviewUnsaved}
	if l.reviewed {
		logger.Error("Draft PR repaired before shutdown needs manual handling: its reviewed rounds have no record",
			"pr_url", l.prURL, "head_sha", head)
		return unsaved
	}
	issue := 0
	if l.issue != nil {
		issue = l.issue.Number
	}
	checkpoint := newReviewCheckpoint(l.records, issue, l.prURL, l.branch, logger)
	if reason := checkpoint.pendingReview(l.reviewerCfg.EffectiveMaxRounds(), head); reason != "" {
		logger.Error("Draft PR repaired during shutdown needs manual handling: its review record was not saved",
			"pr_url", l.prURL, "head_sha", head, "reason", reason)
		return unsaved
	}
	logger.Info("Draft PR repaired during shutdown; run resume --pr to start its review",
		"pr_url", l.prURL, "head_sha", head, "review_round", 1)
	return conflictAction{stop: true, outcome: monitorCanceled}
}

func idleStopped(ctx context.Context) bool {
	return ctx.Err() != nil || shutdown.SchedulingStopped(ctx)
}
