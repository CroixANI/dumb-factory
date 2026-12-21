package delivery

import (
	"context"
	"errors"

	"dumb-factory/internal/store"
)

func (t *Telemetry) beginResume(req store.ResumeRequest, p *PreparedResume, slot int, replyLost bool) (*runTrace, store.ResumeEvent) {
	reason := "accepted"
	if replyLost {
		reason = "reply-write-failed"
	}
	event := store.ResumeEvent{
		RequestID: req.ID, PR: req.PR, HeadSHA: req.ObservedSHA,
		Step: string(p.Decision.Action), Round: p.Decision.Round, Reason: reason,
	}
	stage := store.StagePublishingPR
	switch p.Decision.Action {
	case ResumeActionFix, ResumeActionPushFix:
		stage = store.StageFixing
	case ResumeActionReview:
		stage = store.StageReviewing
	}
	tr := t.begin(store.BlueprintIssue, store.RunSummary{
		Kind: store.KindResume, Slot: slot, IssueNumber: p.Issue.Number,
		PRURL: p.PRURL, Branch: p.auth.binding().branch, Stage: stage,
	})
	if tr != nil {
		tr.mu.Lock()
		tr.send(&store.Event{Type: store.EventResumeAccepted, Stage: stage, Status: store.StatusRunning, BlueprintID: tr.blueprint, Resume: &event})
		tr.mu.Unlock()
	}
	return tr, event
}

// ResumeFailureReason reports a fixed code. Error messages may contain
// findings, commands or local paths.
func ResumeFailureReason(err error) string {
	var refusal *ResumeRefusal
	switch {
	case err == nil:
		return "ready"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.As(err, &refusal):
		return string(refusal.Code)
	default:
		return "operational-failure"
	}
}

func resumeOutcomeReason(ctx context.Context, result ResumeResult, err error) string {
	reason := ResumeFailureReason(err)
	switch {
	case err != nil && ctx.Err() != nil:
		return "canceled"
	case reason == "operational-failure" && result.LastStep.Reason != "":
		return string(result.LastStep.Reason)
	default:
		return reason
	}
}

func (tr *runTrace) resumeIdentity(b *resumeBinding) {
	if tr == nil || b == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.sum.IssueNumber != b.issue || tr.sum.Branch != b.branch || tr.sum.PRURL != b.url {
		tr.sum.IssueNumber, tr.sum.Branch, tr.sum.PRURL = b.issue, b.branch, b.url
		tr.send(nil)
	}
}

func (tr *runTrace) resumeOutcome(event store.ResumeEvent, result ResumeResult, reason string, waitMerge bool) {
	if tr == nil {
		return
	}
	event.HeadSHA, event.Reason = result.Target.Head, reason
	if result.Action != "" {
		event.Step, event.Round = string(result.Action), result.Round
	}
	ev := store.Event{Type: store.EventResumeOutcome, Resume: &event}
	switch reason {
	case "ready":
		if !waitMerge {
			tr.finishEvent(store.StatusSucceeded, store.StageCompleted, reason, ev)
			return
		}
		tr.mu.Lock()
		tr.sum.Stage = store.StageWaitingMerge
		ev.Stage, ev.Status, ev.BlueprintID = tr.sum.Stage, tr.sum.Status, tr.blueprint
		tr.send(&ev)
		tr.mu.Unlock()
	case "canceled":
		tr.finishEvent(store.StatusInterrupted, "", reason, ev)
	default:
		tr.finishEvent(store.StatusFailed, store.StageFailed, reason, ev)
	}
}
