package main

import (
	"context"
	"errors"
	"log/slog"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/store"
)

func resumeOptions(owner *store.RepoLock, d *delivery.Delivery, tele *telemetry, logger *slog.Logger) *factory.ResumeOptions {
	target := func(req store.ResumeRequest) delivery.ResumeTarget {
		return delivery.ResumeTarget{Repo: req.Repository, PR: req.PR, Head: req.ObservedSHA}
	}
	return &factory.ResumeOptions{
		Owner:   owner,
		Watched: func(req store.ResumeRequest) bool { return d.ResumeWatched(target(req)) },
		Prepare: func(ctx context.Context, req store.ResumeRequest) (factory.ResumeWork, error) {
			prepared, err := d.PrepareResume(ctx, target(req))
			if err != nil {
				logger.Debug("resume preflight refused", "request_id", req.ID, "pr", req.PR, "head", req.ObservedSHA,
					"reason", resumeFailureReason(delivery.ResumeResult{}, err))
				return factory.ResumeWork{}, err
			}
			return factory.ResumeWork{
				Issue: prepared.Issue.Number, ReopenCount: prepared.Issue.ReopenCount,
				Reserve: prepared.Reserve, Release: prepared.Release,
				Run: func(ctx context.Context, slot int, replyLost bool) factory.WorkResult {
					trace := tele.beginResume(req, slot, prepared.Issue.Number, prepared.PRURL, prepared.Decision, replyLost)
					result, err := prepared.Run(ctx, slot)
					reason := resumeFailureReason(result, err)
					trace.outcome(result, reason)
					logger.Info("resume review ended", "request_id", req.ID, "pr", req.PR, "head", result.Target.Head,
						"step", result.Action, "round", result.Round, "reason", reason)
					switch {
					case err == nil:
						outcome := workResult(prepared.WaitMerge(ctx, slot, result))
						trace.finish(outcome)
						return outcome
					case ctx.Err() != nil:
						return factory.WorkCanceled
					default:
						// An open PR still claims this issue, as for an ordinary escalation.
						return factory.WorkEscalated
					}
				},
			}, nil
		},
	}
}

// resumeFailureReason uses codes produced by the resume executor. Error
// messages can contain findings, commands or local paths.
func resumeFailureReason(result delivery.ResumeResult, err error) string {
	var refusal *delivery.ResumeRefusal
	switch {
	case err == nil:
		return "ready"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.As(err, &refusal):
		return string(refusal.Code)
	case result.LastStep.Reason != "":
		return string(result.LastStep.Reason)
	default:
		return "operational-failure"
	}
}

type resumeTrace struct {
	writer *store.Writer
	sum    store.RunSummary
	event  store.ResumeEvent
}

func (t *telemetry) beginResume(req store.ResumeRequest, slot, issue int, prURL string, decision delivery.ResumeDecision, replyLost bool) *resumeTrace {
	if t == nil {
		return nil
	}
	sum, err := t.w.Begin(store.RunSummary{Kind: store.KindResume, Slot: slot, IssueNumber: issue, PRURL: prURL})
	if err != nil {
		t.logger.Warn("could not start resume telemetry")
		return nil
	}
	reason := "accepted"
	if replyLost {
		reason = "reply-write-failed"
	}
	trace := &resumeTrace{writer: t.w, sum: sum, event: store.ResumeEvent{
		RequestID: req.ID, PR: req.PR, HeadSHA: req.ObservedSHA, Step: string(decision.Action), Round: decision.Round, Reason: reason,
	}}
	switch decision.Action {
	case delivery.ResumeActionFix, delivery.ResumeActionPushFix:
		trace.sum.Stage = store.StageFixing
	case delivery.ResumeActionReview:
		trace.sum.Stage = store.StageReviewing
	default:
		trace.sum.Stage = store.StagePublishingPR
	}
	trace.writer.Update(trace.sum, &store.Event{Type: store.EventResumeAccepted, Stage: trace.sum.Stage, Status: trace.sum.Status, Resume: &trace.event})
	return trace
}

func (t *resumeTrace) outcome(result delivery.ResumeResult, reason string) {
	if t == nil {
		return
	}
	t.event.HeadSHA = result.Target.Head
	if result.Action != "" {
		t.event.Step, t.event.Round = string(result.Action), result.Round
	}
	t.event.Reason = reason
	switch reason {
	case "ready":
		t.sum.Stage = store.StageWaitingMerge
	case "canceled":
		t.end(store.StatusInterrupted, t.sum.Stage)
	default:
		t.end(store.StatusFailed, store.StageFailed)
	}
	t.writer.Update(t.sum, &store.Event{Type: store.EventResumeOutcome, Stage: t.sum.Stage, Status: t.sum.Status, Resume: &t.event})
}

func (t *resumeTrace) end(status store.Status, stage store.Stage) {
	now := t.writer.Now().UTC()
	t.sum.Status, t.sum.Stage, t.sum.FinishedAt = status, stage, &now
	t.sum.DurationMS = max(0, now.Sub(t.sum.StartedAt).Milliseconds())
}

func (t *resumeTrace) finish(outcome factory.WorkResult) {
	if t == nil {
		return
	}
	switch outcome {
	case factory.WorkMerged:
		t.end(store.StatusSucceeded, store.StageCompleted)
	case factory.WorkHandoff, factory.WorkEscalated:
		t.end(store.StatusEscalated, store.StageEscalated)
	case factory.WorkCanceled:
		t.end(store.StatusInterrupted, t.sum.Stage)
	default:
		t.end(store.StatusFailed, store.StageFailed)
	}
	t.writer.Update(t.sum, &store.Event{Type: store.EventStage, Stage: t.sum.Stage, Status: t.sum.Status, Note: outcome.String()})
}
